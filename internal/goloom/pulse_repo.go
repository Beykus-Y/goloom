package goloom

// A sparse public source view, not a local clone. All remote lookups use Git
// object IDs from a pinned commit. Paths never become host filesystem paths.
import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"path"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

const sourcePageSize = 24
const sourceDepth = 8

var sourceComponent = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_ .-]{0,95}$`)

func sourcePath(name string) bool {
	if len(name) > 360 || name == "" {
		return false
	}
	parts := strings.Split(name, "/")
	if len(parts) > sourceDepth {
		return false
	}
	for _, p := range parts {
		if !sourceComponent.MatchString(p) || strings.TrimSpace(p) != p || strings.HasSuffix(p, ".") || !sourceVisible(p) {
			return false
		}
	}
	return true
}
func sourceVisible(p string) bool {
	s := strings.ToLower(p)
	if s == "secrets" || s == "secret" || s == "ssh" || s == "private-keys" || strings.HasPrefix(s, ".") || strings.HasSuffix(s, ".env") || strings.Contains(s, "credentials") || strings.Contains(s, "keystore") || strings.HasPrefix(s, "id_rsa") || strings.HasPrefix(s, "id_ed25519") || strings.HasPrefix(s, "secret.") || strings.HasPrefix(s, "secrets.") {
		return false
	}
	switch path.Ext(s) {
	case ".pem", ".key", ".p12", ".pfx", ".jks", ".kdbx", ".sqlite", ".db":
		return false
	}
	return true
}
func sourceFolder(e gitEntry) bool {
	return e.Type == "tree" && e.Mode == "040000" && gitSHA.MatchString(e.SHA)
}
func sourceBlob(e gitEntry) bool {
	return e.Type == "blob" && e.Mode == "100644" && gitSHA.MatchString(e.SHA) && e.Size >= 0 && e.Size <= gitBlobLimit
}
func sourceText(b []byte) bool {
	return len(b) <= gitBlobLimit && utf8.Valid(b) && bytes.IndexByte(b, 0) < 0
}

// A single lookup is bounded to one public-repository check, one commit,
// at most eight nonrecursive trees and one blob. Only GitHub's fixed API is used.
func (a *App) sourceTree(ctx context.Context, s gitState, folder string) ([]gitEntry, error) {
	if folder != "" && !sourcePath(folder) {
		return nil, errors.New("invalid source directory")
	}
	if e := a.gitPublic(ctx, s.Repo); e != nil {
		return nil, e
	}
	var commit struct{ Tree struct{ SHA string } }
	if e := a.gitJSON(ctx, "", http.MethodGet, "/repos/"+s.Repo+"/git/commits/"+s.Head, nil, &commit); e != nil {
		return nil, e
	}
	oid := commit.Tree.SHA
	var parts []string
	if folder != "" {
		parts = strings.Split(folder, "/")
	}
	for i := 0; ; i++ {
		if !gitSHA.MatchString(oid) {
			return nil, errors.New("invalid source tree identifier")
		}
		var page struct {
			Tree      []gitEntry
			Truncated bool
		}
		if e := a.gitJSON(ctx, "", http.MethodGet, "/repos/"+s.Repo+"/git/trees/"+oid, nil, &page); e != nil {
			return nil, e
		}
		if page.Truncated || len(page.Tree) > 5000 {
			return nil, errors.New("directory exceeds snapshot limits")
		}
		if i == len(parts) {
			return page.Tree, nil
		}
		oid = ""
		for _, e := range page.Tree {
			if e.Path == parts[i] && sourceFolder(e) {
				oid = e.SHA
				break
			}
		}
		if oid == "" {
			return nil, errors.New("source directory not present in this snapshot")
		}
	}
}
func (a *App) browseSource(ctx context.Context, u user, s gitState, folder string, offset int) (map[string]any, error) {
	if offset < 0 || offset > 5000 {
		return nil, errors.New("invalid directory offset")
	}
	tree, e := a.sourceTree(ctx, s, folder)
	if e != nil {
		return nil, e
	}
	type entry struct {
		Name string `json:"name"`
		Kind string `json:"kind"`
	}
	out := []entry{}
	for _, v := range tree {
		n := v.Path
		if folder != "" {
			n = folder + "/" + n
		}
		if strings.Contains(v.Path, "/") || !sourcePath(n) {
			continue
		}
		switch {
		case sourceFolder(v):
			out = append(out, entry{v.Path, "directory"})
		case sourceBlob(v):
			if folder != "" || s.Manifest[n] != "" {
				out = append(out, entry{v.Path, "file"})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	start := min(offset, len(out))
	end := min(start+sourcePageSize, len(out))
	result := map[string]any{"kind": "snapshot", "can_write": a.cfg.gitRepos[s.Repo], "repo": s.Repo, "ref": s.Branch, "sha": s.Head, "directory": folder, "entries": out[start:end]}
	if end < len(out) {
		result["next_offset"] = end
	}
	return result, nil
}

// Overlay rows belong to a chat and cascade with its snapshot. The user must
// review these edits before commit; they do not touch the live branch.
func (a *App) readSource(ctx context.Context, u user, chat, name string) ([]byte, string, gitState, error) {
	var s gitState
	if a.db == nil || !sourcePath(name) || !strings.Contains(name, "/") {
		return nil, "", s, errors.New("invalid source path")
	}
	s, e := a.gitBase(ctx, u, chat)
	if e != nil {
		return nil, "", s, errors.New("open a public repository in this chat first")
	}
	var raw []byte
	var oid string
	e = a.db.QueryRow(ctx, `SELECT body,base_blob FROM git_source_edits WHERE chat_id=$1 AND path=$2`, chat, name).Scan(&raw, &oid)
	if e == nil {
		if !sourceText(raw) || !gitSHA.MatchString(oid) {
			return nil, "", s, errors.New("invalid snapshot edit")
		}
		return raw, oid, s, nil
	}
	if !errors.Is(e, pgx.ErrNoRows) {
		return nil, "", s, errors.New("could not load snapshot edit")
	}
	tree, e := a.sourceTree(ctx, s, path.Dir(name))
	if e != nil {
		return nil, "", s, e
	}
	for _, v := range tree {
		if v.Path == path.Base(name) && sourceBlob(v) {
			raw, e := a.gitBlob(ctx, s.Repo, v.SHA)
			if e != nil {
				return nil, "", s, e
			}
			if len(raw) != v.Size || !sourceText(raw) {
				return nil, "", s, errors.New("source is not bounded UTF-8 text")
			}
			// Opening a nested source also selects that file for the next explicitly approved offline sandbox.
			tx, err := a.db.Begin(ctx)
			if err != nil {
				return nil, "", s, err
			}
			defer tx.Rollback(ctx)
			var head string
			if err = tx.QueryRow(ctx, `SELECT head FROM git_workspaces WHERE user_id=$1 AND chat_id=$2 FOR UPDATE`, u.ID, chat).Scan(&head); err != nil || head != s.Head {
				return nil, "", s, errors.New("snapshot changed; reopen the source")
			}
			var count, size int
			if err = tx.QueryRow(ctx, `SELECT count(*),coalesce(sum(octet_length(body)),0) FROM git_source_edits WHERE chat_id=$1 AND path<>$2`, chat, name).Scan(&count, &size); err != nil {
				return nil, "", s, err
			}
			if count >= gitMaxEntries || size+len(raw) > gitImportBudget {
				return nil, "", s, errors.New("nested source budget reached; use a new chat for another selection")
			}
			if _, err = tx.Exec(ctx, `INSERT INTO git_source_edits(chat_id,path,base_blob,body) VALUES($1,$2,$3,$4) ON CONFLICT(chat_id,path) DO NOTHING`, chat, name, v.SHA, raw); err != nil {
				return nil, "", s, err
			}
			if err = tx.QueryRow(ctx, `SELECT body,base_blob FROM git_source_edits WHERE chat_id=$1 AND path=$2`, chat, name).Scan(&raw, &oid); err != nil || oid != v.SHA {
				return nil, "", s, errors.New("snapshot changed; reread the source")
			}
			if err = tx.Commit(ctx); err != nil {
				return nil, "", s, err
			}
			return raw, v.SHA, s, nil
		}
	}
	return nil, "", s, errors.New("no regular source file at that path in the pinned snapshot")
}
func (a *App) editSource(ctx context.Context, u user, chat, name, old, replacement string) (fileEntry, error) {
	var out fileEntry
	if old == "" {
		return out, errors.New("nested edits require an existing file and one exact nonempty match")
	}
	raw, oid, s, e := a.readSource(ctx, u, chat, name)
	if e != nil {
		return out, e
	}
	before := string(raw)
	i := strings.Index(before, old)
	if i < 0 || strings.Contains(before[i+1:], old) {
		return out, errors.New("edit conflict; exact match must occur once")
	}
	data := []byte(before[:i] + replacement + before[i+len(old):])
	return a.saveSourceEdit(ctx, u, chat, name, raw, oid, s, data)
}

// Commit a prepared edit only against the exact head and source bytes read.
func (a *App) saveSourceEdit(ctx context.Context, u user, chat, name string, raw []byte, oid string, s gitState, data []byte) (fileEntry, error) {
	var out fileEntry
	if !nestedEditReviewable(raw) || !nestedEditReviewable(data) {
		return out, errors.New("nested edit is too large for exact review")
	}
	tx, e := a.db.Begin(ctx)
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	var locked string
	if e = tx.QueryRow(ctx, `SELECT head FROM git_workspaces WHERE user_id=$1 AND chat_id=$2 FOR UPDATE`, u.ID, chat).Scan(&locked); e != nil || locked != s.Head {
		return out, errors.New("snapshot changed; reread before editing")
	}
	var current []byte
	e = tx.QueryRow(ctx, `SELECT body FROM git_source_edits WHERE chat_id=$1 AND path=$2`, chat, name).Scan(&current)
	if e != nil && !errors.Is(e, pgx.ErrNoRows) {
		return out, e
	}
	if (e == nil && !bytes.Equal(current, raw)) || (errors.Is(e, pgx.ErrNoRows) && blobID(raw) != oid) {
		return out, errors.New("edit conflict; reread before editing")
	}
	{
		var count, total int
		if e = tx.QueryRow(ctx, `SELECT count(*),coalesce(sum(octet_length(body)),0) FROM git_source_edits WHERE chat_id=$1 AND path<>$2`, chat, name).Scan(&count, &total); e != nil {
			return out, e
		}
		if count >= gitMaxEntries || total+len(data) > gitImportBudget {
			return out, errors.New("nested edit budget exceeded")
		}
		_, e = tx.Exec(ctx, `INSERT INTO git_source_edits(chat_id,path,base_blob,body) VALUES($1,$2,$3,$4) ON CONFLICT(chat_id,path) DO UPDATE SET body=EXCLUDED.body`, chat, name, oid, data)
	}
	if e != nil {
		return out, errors.New("could not save snapshot edit")
	}
	if e = tx.Commit(ctx); e != nil {
		return out, errors.New("could not commit snapshot edit")
	}
	return fileEntry{name, int64(len(data))}, nil
}

// An edit chain cannot enter a state where the original or final bytes
// exceed the half-budget applied by the two-sided Git review.
func nestedEditReviewable(text []byte) bool {
	return len(text) <= 32<<10 && bytes.Count(text, []byte{'\n'}) <= 750 && sourceText(text)
}

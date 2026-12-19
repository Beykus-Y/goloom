package goloom

// A read-only checkout obtained by the server, not a credentialed shell.
// Only archive bytes from immutable Git blobs are forwarded to the sandbox.
import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

const cloneZipMax = 8 << 20
const cloneBytesMax = 20 << 20
const cloneFileMax = 3000
const cloneNodeMax = 7500

type repoCloneMeta struct {
	SHA256 string `json:"sha256"`
	Commit string `json:"commit"`
	Files  int    `json:"files"`
	Bytes  int    `json:"bytes"`
}
type repoCloneInput struct {
	Archive []byte `json:"archive"`
	repoCloneMeta
}
type cloneArgs struct {
	Repo string `json:"repo"`
	Ref  string `json:"ref"`
}
type cloneReceipt struct {
	repoCloneMeta
	Repo    string `json:"repo"`
	Ref     string `json:"ref"`
	Path    string `json:"sandbox_path"`
	Omitted int    `json:"omitted_entries"`
	Kind    string `json:"kind"`
}

const cloneRoot = "/workspace/repo"

func cloneSpec() toolSpec {
	return spec("repo_clone", "Fetch a pinned read-only GitHub source checkout for this chat's Bash/Python. Supply owner/name and branch or exact commit. Read sandbox_path with pwd, ls, cat, sed, grep, find; no .git history or remote writes. Private repositories need this chat owner's explicit /clone owner/name ref request. Output reports the omitted entry count.", "repo", "ref")
}
func (a *App) repoCloneMeta(ctx context.Context, u user, chat string) (*repoCloneMeta, error) {
	if a.db == nil {
		return nil, nil
	}
	var m repoCloneMeta
	e := a.db.QueryRow(ctx, `SELECT digest,commit_sha,files,expanded FROM repo_clones WHERE user_id=$1 AND chat_id=$2`, u.ID, chat).Scan(&m.SHA256, &m.Commit, &m.Files, &m.Bytes)
	if errors.Is(e, pgx.ErrNoRows) {
		return nil, nil
	}
	if e != nil {
		return nil, errors.New("Could not read checkout identity")
	}
	return &m, nil
}
func (a *App) loadRepoClone(ctx context.Context, u user, chat string) (*repoCloneInput, error) {
	if a.db == nil {
		return nil, nil
	}
	var v repoCloneInput
	e := a.db.QueryRow(ctx, `SELECT digest,commit_sha,files,expanded,archive FROM repo_clones WHERE user_id=$1 AND chat_id=$2`, u.ID, chat).Scan(&v.SHA256, &v.Commit, &v.Files, &v.Bytes, &v.Archive)
	if errors.Is(e, pgx.ErrNoRows) {
		return nil, nil
	}
	if e != nil {
		return nil, errors.New("Could not read checkout")
	}
	return &v, nil
}
func cloneNames(in cloneArgs) (string, string, bool) {
	repo := strings.ToLower(strings.TrimSpace(in.Repo))
	ref := strings.TrimSpace(in.Ref)
	return repo, ref, gitRepoValid(repo) && gitBranchValid(ref)
}
func (a *App) repoCloneTool(ctx context.Context, u user, chat, args string) string {
	var in cloneArgs
	if !decodeToolArgs(args, &in) {
		return "Error: repo_clone expects repo and ref"
	}
	out, _, err := a.cloneRepo(ctx, u, chat, in, false)
	if err != nil {
		return "Error: " + err.Error()
	}
	return toolJSON(out)
}
func (a *App) repoCloneHTTP(w http.ResponseWriter, r *http.Request, u user) {
	chat, ok := a.ownsChat(w, r, u)
	if !ok {
		return
	}
	if r.Method == http.MethodDelete {
		unlock := a.lockWorkspace(chat)
		defer unlock()
		if _, err := a.db.Exec(r.Context(), `DELETE FROM repo_clones WHERE user_id=$1 AND chat_id=$2`, u.ID, chat); err != nil {
			fail(w, 500, "Could not remove checkout")
			return
		}
		w.WriteHeader(204)
		return
	}
	var in cloneArgs
	if !decode(w, r, &in) {
		return
	}
	out, status, e := a.cloneRepo(r.Context(), u, chat, in, true)
	if e != nil {
		fail(w, status, e.Error())
		return
	}
	reply(w, status, out)
}
func (a *App) cloneRepo(ctx context.Context, u user, chat string, in cloneArgs, ownerRequest bool) (*cloneReceipt, int, error) {
	repo, ref, ok := cloneNames(in)
	if !ok || !idValid(chat) || !idValid(u.ID) {
		return nil, 400, errors.New("Use owner/repo and a branch or full commit SHA")
	}
	if a.db == nil {
		return nil, 503, errors.New("Checkout storage unavailable")
	}
	ctx, cancel := context.WithTimeout(ctx, 65*time.Second)
	defer cancel()
	var boundRepo, boundRef, gitRepo string
	var owned bool
	if e := a.db.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM chats WHERE user_id=$1 AND id=$2),COALESCE((SELECT repo FROM repo_clones WHERE user_id=$1 AND chat_id=$2),''),COALESCE((SELECT ref FROM repo_clones WHERE user_id=$1 AND chat_id=$2),''),COALESCE((SELECT repo FROM git_workspaces WHERE user_id=$1 AND chat_id=$2),'')`, u.ID, chat).Scan(&owned, &boundRepo, &boundRef, &gitRepo); e != nil {
		return nil, 500, errors.New("Could not inspect checkout scope")
	}
	if !owned {
		return nil, 404, errors.New("Chat not found")
	}
	if (gitRepo != "" && gitRepo != repo) || (boundRepo != "" && boundRepo != repo) {
		return nil, 409, errors.New("Another repository is pinned in this chat; use another chat or remove its checkout first")
	}
	// Exact user-issued chat command or owner-authenticated HTTP is required
	// before using a private repo. Untrusted file/assistant content is not a grant.
	grant := ownerRequest || boundRepo == repo && boundRef == ref
	if !grant {
		var msg string
		e := a.db.QueryRow(ctx, `SELECT content FROM messages WHERE chat_id=$1 AND role='user' ORDER BY seq DESC LIMIT 1`, chat).Scan(&msg)
		if e != nil && !errors.Is(e, pgx.ErrNoRows) {
			return nil, 500, errors.New("Could not verify checkout request")
		}
		f := strings.Fields(msg)
		grant = len(f) == 3 && f[0] == "/clone" && strings.EqualFold(f[1], repo) && f[2] == ref
	}
	key, e := a.gitKey(ctx, u.ID)
	if e != nil {
		return nil, 500, errors.New("Could not read saved GitHub credentials")
	}
	v, skipped, e := a.fetchClone(ctx, repo, ref, key, grant)
	if e != nil {
		return nil, 422, e
	}
	// Download without holding a workspace lock. Recheck prior binding and pin the
	// whole receipt and bytea in one transaction at the namespace commit point.
	unlock := a.lockWorkspace(chat)
	defer unlock()
	tx, e := a.db.Begin(ctx)
	if e != nil {
		return nil, 500, errors.New("Could not save checkout")
	}
	defer tx.Rollback(ctx)
	var uid string
	if e := tx.QueryRow(ctx, `SELECT id FROM users WHERE id=$1 FOR UPDATE`, u.ID).Scan(&uid); e != nil {
		return nil, 404, errors.New("Account not found")
	}
	if e := tx.QueryRow(ctx, `SELECT id FROM chats WHERE user_id=$1 AND id=$2 FOR UPDATE`, u.ID, chat).Scan(&uid); e != nil {
		return nil, 404, errors.New("Chat not found")
	}
	var currentRepo, currentRef, existingGit string
	var count int
	if e := tx.QueryRow(ctx, `SELECT COALESCE((SELECT repo FROM repo_clones WHERE chat_id=$1),''),COALESCE((SELECT ref FROM repo_clones WHERE chat_id=$1),''),COALESCE((SELECT repo FROM git_workspaces WHERE chat_id=$1),''),(SELECT count(*) FROM repo_clones WHERE user_id=$2)`, chat, u.ID).Scan(&currentRepo, &currentRef, &existingGit, &count); e != nil {
		return nil, 500, errors.New("Could not verify checkout scope")
	}
	if currentRepo != boundRepo || currentRef != boundRef || (existingGit != "" && existingGit != repo) {
		return nil, 409, errors.New("Checkout binding changed; retry in the correct chat")
	}
	if currentRepo == "" && count >= 8 {
		return nil, 409, errors.New("Eight checkouts are already saved; delete an unused checkout or its chat")
	}
	_, e = tx.Exec(ctx, `INSERT INTO repo_clones(chat_id,user_id,repo,ref,commit_sha,digest,files,expanded,archive) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)
	ON CONFLICT(chat_id) DO UPDATE SET ref=EXCLUDED.ref,commit_sha=EXCLUDED.commit_sha,digest=EXCLUDED.digest,files=EXCLUDED.files,expanded=EXCLUDED.expanded,archive=EXCLUDED.archive`, chat, u.ID, repo, ref, v.Commit, v.SHA256, v.Files, v.Bytes, v.Archive)
	if e != nil || tx.Commit(ctx) != nil {
		return nil, 500, errors.New("Could not save checkout")
	}
	return &cloneReceipt{v.repoCloneMeta, repo, ref, cloneRoot, skipped, "filtered_read_only_source_without_git_history"}, 200, nil
}
func (a *App) fetchClone(ctx context.Context, repo, ref, key string, privateGrant bool) (*repoCloneInput, int, error) {
	base := "/repos/" + repo
	anonymousPublic := false
	read := func(token string) (*repoCloneInput, int, error) {
		var meta struct {
			FullName string `json:"full_name"`
			Private  *bool
		}
		if e := a.gitJSON(ctx, token, http.MethodGet, base, nil, &meta); e != nil {
			return nil, 0, e
		}
		if !strings.EqualFold(meta.FullName, repo) || meta.Private == nil {
			return nil, 0, errors.New("GitHub repository identity did not match")
		}
		if token == "" && !*meta.Private {
			anonymousPublic = true
		}
		if *meta.Private && (token == "" || !privateGrant) {
			return nil, 0, errors.New("For this private checkout send /clone " + repo + " " + ref + " ")
		}
		commit := ref
		if !gitSHA.MatchString(commit) {
			var out struct{ Object struct{ SHA, Type string } }
			if e := a.gitJSON(ctx, token, http.MethodGet, base+"/git/ref/heads/"+ref, nil, &out); e != nil {
				return nil, 0, e
			}
			commit = out.Object.SHA
			if out.Object.Type != "commit" || !gitSHA.MatchString(commit) {
				return nil, 0, errors.New("Invalid branch head")
			}
		}
		var cm struct {
			SHA  string
			Tree struct{ SHA string }
		}
		if e := a.gitJSON(ctx, token, http.MethodGet, base+"/git/commits/"+commit, nil, &cm); e != nil {
			return nil, 0, e
		}
		if cm.SHA != commit || !gitSHA.MatchString(cm.Tree.SHA) {
			return nil, 0, errors.New("GitHub commit did not match")
		}
		var tr struct {
			SHA       string
			Tree      []gitEntry
			Truncated bool
		}
		if e := a.gitJSON(ctx, token, http.MethodGet, base+"/git/trees/"+cm.Tree.SHA+"?recursive=1", nil, &tr); e != nil {
			return nil, 0, e
		}
		if tr.SHA != cm.Tree.SHA || tr.Truncated || len(tr.Tree) > cloneNodeMax {
			return nil, 0, errors.New("Git tree incomplete or exceeds 7500 nodes; use repo_open for sparse reads")
		}
		raw, e := a.cloneArchive(ctx, repo, commit, token)
		if e != nil {
			return nil, 0, e
		}
		return normalizeClone(raw, commit, tr.Tree)
	}
	v, n, e := read("")
	var he gitHTTPError
	if key != "" && errors.As(e, &he) && ((anonymousPublic || privateGrant) && (he == 403 || he == 429) || (he == 404 && privateGrant)) {
		return read(key)
	}
	if key != "" && errors.As(e, &he) && (he == 403 || he == 429) && !anonymousPublic && !privateGrant {
		return nil, 0, errors.New("GitHub denied anonymous access before repository visibility could be verified; send /clone " + repo + " " + ref + " to allow use of your saved PAT")
	}
	if errors.As(e, &he) && he == 404 && !privateGrant {
		return nil, 0, errors.New("Repository or ref not found publicly; for private sources send /clone " + repo + " " + ref)
	}
	return v, n, e
}
func (a *App) cloneArchive(ctx context.Context, repo, commit, token string) ([]byte, error) {
	if !gitRepoValid(repo) || !gitSHA.MatchString(commit) {
		return nil, errors.New("Invalid checkout identity")
	}
	client := *a.client
	client.Jar = nil
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	get := func(target, key string) (*http.Response, error) {
		r, e := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
		if e != nil {
			return nil, errors.New("Invalid archive endpoint")
		}
		r.Header.Set("User-Agent", "GoLoom")
		if key != "" {
			r.Header.Set("Authorization", "Bearer "+key)
		}
		resp, e := client.Do(r)
		if e != nil {
			return nil, errors.New("Could not connect to GitHub archive service")
		}
		return resp, nil
	}
	res, e := get(gitHost+"/repos/"+repo+"/zipball/"+commit, token)
	if e != nil {
		return nil, e
	}
	loc := res.Header.Get("Location")
	res.Body.Close()
	if res.StatusCode != 302 && res.StatusCode != 307 {
		return nil, gitHTTPError(res.StatusCode)
	}
	uri, e := url.Parse(loc)
	if len(loc) > 8192 || e != nil || uri.Scheme != "https" || uri.Host != "codeload.github.com" || uri.User != nil || uri.Fragment != "" || uri.RawPath != "" || !(strings.EqualFold(uri.Path, "/"+repo+"/legacy.zip/"+commit) || strings.EqualFold(uri.Path, "/"+repo+"/zip/"+commit)) {
		return nil, errors.New("GitHub archive redirect did not match the pinned repository and commit")
	}
	res, e = get(uri.String(), "")
	if e != nil {
		return nil, e
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return nil, gitHTTPError(res.StatusCode)
	}
	if res.ContentLength > cloneZipMax {
		return nil, errors.New("GitHub archive exceeds 8 MiB; use repo_open for sparse reads")
	}
	raw, e := io.ReadAll(io.LimitReader(res.Body, cloneZipMax+1))
	if e != nil || len(raw) > cloneZipMax {
		return nil, errors.New("Could not read archive within 8 MiB")
	}
	return raw, nil
}
func cloneValidPath(p string) bool {
	if p == "" || len(p) > 512 || !utf8.ValidString(p) || strings.ContainsAny(p, `\:`) || strings.IndexFunc(p, func(r rune) bool { return unicode.IsControl(r) || unicode.In(r, unicode.Cf) }) >= 0 {
		return false
	}
	parts := strings.Split(p, "/")
	if len(parts) > 32 {
		return false
	}
	for _, s := range parts {
		if s == "" || s == "." || s == ".." || len(s) > 255 || strings.TrimSpace(s) != s || strings.HasSuffix(s, ".") {
			return false
		}
	}
	return true
}
func cloneVisible(p string) bool {
	for _, s := range strings.Split(strings.ToLower(p), "/") {
		if !sourceVisible(s) || s == "passwd" || s == "shadow" || s == "password" || s == "passwords" || s == "tokens" || strings.HasPrefix(s, "passwords.") || strings.HasPrefix(s, "access_token.") || strings.HasPrefix(s, "tokens.") {
			return false
		}
	}
	return true
}
func normalizeClone(raw []byte, commit string, tree []gitEntry) (*repoCloneInput, int, error) {
	fail := func(s string) (*repoCloneInput, int, error) { return nil, 0, errors.New(s) }
	if len(raw) > cloneZipMax || len(tree) > cloneNodeMax || !gitSHA.MatchString(commit) {
		return fail("Invalid or oversized checkout")
	}
	z, e := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if e != nil || len(z.File) > cloneNodeMax+1 {
		return fail("Invalid ZIP or too many archive entries")
	}
	manifest := make(map[string]gitEntry, len(tree))
	want := 0
	expanded := 0
	skipped := 0
	nodes := map[string]string{}
	for _, g := range tree {
		if !cloneValidPath(g.Path) {
			return fail("Git tree contains an unsafe path")
		}
		lower := strings.ToLower(g.Path)
		if _, dup := nodes[lower]; dup {
			return fail("Git tree contains colliding paths")
		}
		nodes[lower] = g.Type
		if g.Type == "tree" && g.Mode == "040000" {
			continue
		}
		if !cloneVisible(g.Path) || (g.Type == "commit" && g.Mode == "160000") || (g.Type == "blob" && g.Mode == "120000") {
			skipped++
			continue
		}
		if g.Type != "blob" || (g.Mode != "100644" && g.Mode != "100755") || !gitSHA.MatchString(g.SHA) || g.Size < 0 {
			return fail("Unsupported object in Git tree")
		}
		if g.Size > cloneBytesMax-expanded || want >= cloneFileMax {
			return fail("Checkout exceeds 20 MiB or 3000 files; use repo_open for sparse reads")
		}
		manifest[g.Path] = g
		want++
		expanded += g.Size
	}
	if want == 0 {
		return fail("No eligible regular files in this repository")
	}
	var out bytes.Buffer
	w := zip.NewWriter(&out)
	prefix := ""
	seen := map[string]bool{}
	for _, f := range z.File {
		n := strings.TrimSuffix(f.Name, "/")
		root, rel, _ := strings.Cut(n, "/")
		if !cloneValidPath(root) || strings.HasPrefix(root, ".") || (rel != "" && !cloneValidPath(rel)) {
			return fail("Unsafe archive path")
		}
		if prefix == "" {
			prefix = root
		}
		if prefix != root || seen[n] {
			return fail("Archive prefix or entry collision")
		}
		seen[n] = true
		if rel == "" {
			if !f.FileInfo().IsDir() {
				return fail("Archive lacks a repository root")
			}
			continue
		}
		if f.FileInfo().IsDir() {
			if _, wantFile := manifest[rel]; wantFile {
				return fail("Expected a file, not directory")
			}
			continue
		}
		g, wantFile := manifest[rel]
		if !wantFile {
			if _, known := nodes[strings.ToLower(rel)]; !known {
				return fail("File not present in the pinned tree")
			}
			continue
		}
		if !f.Mode().IsRegular() || int64(g.Size) != int64(f.UncompressedSize64) {
			return fail("Archive file differs from pinned Git blob")
		}
		r, e := f.Open()
		if e != nil {
			return fail("Could not read ZIP entry")
		}
		b, e := io.ReadAll(io.LimitReader(r, int64(g.Size)+1))
		closeErr := r.Close()
		if e != nil || closeErr != nil || len(b) != g.Size || blobID(b) != g.SHA {
			return fail("File digest differs from pinned Git blob (LFS/export may differ); use repo_open")
		}
		h := &zip.FileHeader{Name: rel, Method: zip.Deflate}
		h.SetMode(0644)
		dst, e := w.CreateHeader(h)
		if e != nil {
			return fail("Could not normalize archive")
		}
		if _, e = dst.Write(b); e != nil {
			return fail("Could not normalize file")
		}
		delete(manifest, rel)
	}
	if len(manifest) != 0 {
		return fail("GitHub archive omitted eligible files; no partial checkout saved")
	}
	if e := w.Close(); e != nil || out.Len() > cloneZipMax {
		return fail("Normalized archive exceeds 8 MiB")
	}
	digest := sha256.Sum256(out.Bytes())
	return &repoCloneInput{out.Bytes(), repoCloneMeta{hex.EncodeToString(digest[:]), commit, want, expanded}}, skipped, nil
}

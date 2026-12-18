package goloom

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha1" // Git's blob identity format, not a security primitive.
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/mail"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

const gitHost = "https://api.github.com"
const gitBlobLimit = 256 << 10
const gitImportBudget = 4 << 20
const gitMaxEntries = 48
const gitAAD = gitHost + "/personal-access-token"

var gitRepoSyntax = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,38}/[a-z0-9_.-]{1,100}$`)
var gitBranchSyntax = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,254}$`)
var gitSHA = regexp.MustCompile(`^[a-f0-9]{40}$`)

type gitProfile struct {
	Enabled    bool     `json:"enabled"`
	PublicRead bool     `json:"public_read"`
	HasKey     bool     `json:"has_key"`
	Name       string   `json:"author_name"`
	Email      string   `json:"author_email"`
	Repos      []string `json:"allowed_repos"`
}
type gitState struct {
	Repo, Branch, Head                          string
	ChatID                                      string
	Manifest                                    map[string]string
	Isolated                                    bool
	WorkflowMode, WorkflowBase, WorkflowPending string
	WorkflowBranches                            []string
	AutoIssues                                  bool
	IssueDraft                                  *issueDraft
}
type gitChange struct {
	Name     string `json:"name"`
	Status   string `json:"status"`
	data     []byte
	original string
}
type gitStatus struct {
	CanWrite     bool        `json:"can_write"`
	Repo         string      `json:"repo"`
	Branch       string      `json:"branch"`
	ExpectedHead string      `json:"expected_head"`
	PreviewID    string      `json:"preview_id"`
	Changes      []gitChange `json:"changes"`
}
type gitEntry struct {
	Path string
	Mode string
	Type string
	SHA  string
	Size int
}

func gitBranchValid(s string) bool {
	if !gitBranchSyntax.MatchString(s) || strings.Contains(s, "..") || strings.HasSuffix(s, ".") {
		return false
	}
	for _, part := range strings.Split(s, "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}
func gitRepoValid(repo string) bool {
	if !gitRepoSyntax.MatchString(repo) {
		return false
	}
	_, name, _ := strings.Cut(repo, "/")
	// The API owns repository naming. Never allow a traversal segment.
	return name != "." && name != ".."
}
func gitRepos(raw string) map[string]bool {
	res := map[string]bool{}
	for _, r := range strings.Split(raw, ",") {
		r = strings.ToLower(strings.TrimSpace(r))
		if gitRepoValid(r) {
			res[r] = true
		}
	}
	return res
}
func (a *App) gitSettings(w http.ResponseWriter, r *http.Request, u user) {
	out := gitProfile{Enabled: true, PublicRead: true, Repos: []string{}}
	for repo := range a.cfg.gitRepos {
		out.Repos = append(out.Repos, repo)
	}
	sort.Strings(out.Repos)
	var blob []byte
	ctx := r.Context()
	if r.Method == "PUT" {
		var in struct {
			Name  string  `json:"author_name"`
			Email string  `json:"author_email"`
			Key   *string `json:"api_key"`
		}
		if !decode(w, r, &in) {
			return
		}
		out.Name = strings.TrimSpace(in.Name)
		out.Email = strings.TrimSpace(in.Email)
		addr, e := mail.ParseAddress(out.Email)
		if len(out.Name) > 160 || strings.IndexFunc(out.Name, unicode.IsControl) >= 0 || len(out.Email) > 254 || out.Email != "" && (e != nil || addr.Address != out.Email) {
			fail(w, 400, "Invalid Git author information")
			return
		}
		replace := in.Key != nil
		if replace {
			key := strings.TrimSpace(*in.Key)
			if len(key) > 256 || strings.IndexFunc(key, func(r rune) bool { return r < 33 || r > 126 }) >= 0 {
				fail(w, 400, "Invalid GitHub access token")
				return
			}
			if key != "" {
				blob, e = a.seal(u.ID, "git", gitAAD, key)
				if e != nil {
					fail(w, 500, "Could not encrypt GitHub access token")
					return
				}
			}
		}
		e = a.db.QueryRow(ctx, `INSERT INTO git_profiles(user_id,author_name,author_email,secret) VALUES($1,$2,$3,$4)
   ON CONFLICT(user_id) DO UPDATE SET author_name=EXCLUDED.author_name,author_email=EXCLUDED.author_email,secret=CASE WHEN $5 THEN EXCLUDED.secret ELSE git_profiles.secret END
   RETURNING secret`, u.ID, out.Name, out.Email, blob, replace).Scan(&blob)
		if e != nil {
			fail(w, 500, "Could not save Git settings")
			return
		}
	} else {
		e := a.db.QueryRow(ctx, `SELECT author_name,author_email,secret FROM git_profiles WHERE user_id=$1`, u.ID).Scan(&out.Name, &out.Email, &blob)
		if e != nil && !errors.Is(e, pgx.ErrNoRows) {
			fail(w, 500, "Could not load Git settings")
			return
		}
	}
	out.HasKey = len(blob) > 0
	reply(w, 200, out)
}
func (a *App) gitKey(ctx context.Context, userID string) (string, error) {
	var blob []byte
	e := a.db.QueryRow(ctx, `SELECT secret FROM git_profiles WHERE user_id=$1`, userID).Scan(&blob)
	if errors.Is(e, pgx.ErrNoRows) || e == nil && len(blob) == 0 {
		return "", nil
	}
	if e != nil {
		return "", e
	}
	return a.open(userID, "git", gitAAD, blob)
}
func (a *App) gitJSON(ctx context.Context, key, method, endpoint string, payload, v any) error {
	var body io.Reader
	if payload != nil {
		raw, e := json.Marshal(payload)
		if e != nil {
			return e
		}
		body = bytes.NewReader(raw)
	}
	req, e := http.NewRequestWithContext(ctx, method, gitHost+endpoint, body)
	if e != nil {
		return errors.New("Could not encode GitHub request")
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "GoLoom")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	res, e := a.client.Do(req)
	if e != nil {
		return errors.New("Could not connect to GitHub")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK && res.StatusCode != http.StatusCreated {
		return gitHTTPError(res.StatusCode)
	}
	d := json.NewDecoder(io.LimitReader(res.Body, 4<<20))
	if d.Decode(v) != nil || d.Decode(&struct{}{}) != io.EOF {
		return errors.New("Invalid GitHub response")
	}
	return nil
}
func (a *App) gitPublic(ctx context.Context, repo string) error {
	if !gitRepoValid(repo) {
		return errors.New("Invalid GitHub repository: use owner/name")
	}
	var x struct {
		FullName string `json:"full_name"`
		Private  *bool
	}
	if e := a.gitJSON(ctx, "", "GET", "/repos/"+repo, nil, &x); e != nil {
		return e
	}
	if x.Private == nil || *x.Private || !strings.EqualFold(x.FullName, repo) {
		return errors.New("Only a matching public GitHub repository is supported")
	}
	return nil
}
func (a *App) gitBlob(ctx context.Context, repo, oid string) ([]byte, error) {
	if !gitSHA.MatchString(oid) {
		return nil, errors.New("Invalid Git blob identifier")
	}
	var b struct {
		Content, Encoding, SHA string
		Size                   int
	}
	if e := a.gitJSON(ctx, "", "GET", "/repos/"+repo+"/git/blobs/"+oid, nil, &b); e != nil {
		return nil, e
	}
	if b.Size < 0 || b.Size > gitBlobLimit || b.SHA != oid || b.Encoding != "base64" {
		return nil, errors.New("GitHub blob is not a supported small file")
	}
	raw, e := base64.StdEncoding.DecodeString(b.Content)
	if e != nil || len(raw) != b.Size || blobID(raw) != oid {
		return nil, errors.New("GitHub blob integrity check failed")
	}
	return raw, nil
}
func blobID(b []byte) string {
	h := sha1.New()
	fmt.Fprintf(h, "blob %d\x00", len(b))
	h.Write(b)
	return hex.EncodeToString(h.Sum(nil))
}
func (a *App) fetchGitSnapshot(ctx context.Context, repo, branch string) (string, []gitEntry, error) {
	if e := a.gitPublic(ctx, repo); e != nil {
		return "", nil, e
	}
	var ref struct{ Object struct{ SHA, Type string } }
	if e := a.gitJSON(ctx, "", "GET", "/repos/"+repo+"/git/ref/heads/"+branch, nil, &ref); e != nil {
		return "", nil, e
	}
	head := ref.Object.SHA
	if ref.Object.Type != "commit" || !gitSHA.MatchString(head) {
		return "", nil, errors.New("Invalid branch head")
	}
	var commit struct{ Tree struct{ SHA string } }
	if e := a.gitJSON(ctx, "", "GET", "/repos/"+repo+"/git/commits/"+head, nil, &commit); e != nil {
		return "", nil, e
	}
	if !gitSHA.MatchString(commit.Tree.SHA) {
		return "", nil, errors.New("Invalid Git tree identifier")
	}
	var tree struct {
		Truncated bool
		Tree      []gitEntry
	}
	if e := a.gitJSON(ctx, "", "GET", "/repos/"+repo+"/git/trees/"+commit.Tree.SHA, nil, &tree); e != nil {
		return "", nil, e
	}
	if tree.Truncated || len(tree.Tree) > 5000 {
		return "", nil, errors.New("GitHub tree exceeds snapshot limits")
	}
	return head, tree.Tree, nil
}
func (a *App) gitImport(w http.ResponseWriter, r *http.Request, u user) {
	c, ok := a.ownsChat(w, r, u)
	if !ok {
		return
	}
	var in struct {
		Repo   string `json:"repo"`
		Branch string `json:"branch"`
	}
	if !decode(w, r, &in) {
		return
	}
	repo := strings.ToLower(strings.TrimSpace(in.Repo))
	branch := strings.TrimSpace(in.Branch)
	if !gitRepoValid(repo) || !gitBranchValid(branch) {
		fail(w, 400, "Use a public GitHub repository in owner/name form and an existing branch name")
		return
	}
	if _, busy := a.chatRuns.LoadOrStore(c, true); busy {
		fail(w, 409, "Chat has a request in progress")
		return
	}
	defer a.chatRuns.Delete(c)
	ctx, cancel := context.WithTimeout(r.Context(), 55*time.Second)
	defer cancel()
	out, code, e := a.importGitSnapshot(ctx, u, c, repo, branch)
	if e != nil {
		fail(w, code, e.Error())
		return
	}
	reply(w, code, out)
}

func (a *App) importGitSnapshot(ctx context.Context, u user, c, repo, branch string) (map[string]any, int, error) {
	var bound, owned bool
	if e := a.db.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM chats WHERE user_id=$1 AND id=$2),EXISTS(SELECT 1 FROM git_workspaces WHERE chat_id=$2)`, u.ID, c).Scan(&owned, &bound); e != nil {
		return nil, 500, errors.New("Could not inspect workflow")
	}
	if !owned {
		return nil, 404, errors.New("Chat not found")
	}
	if bound {
		return nil, 409, errors.New("Use a new chat for another GitHub snapshot")
	}
	if !gitRepoValid(repo) || !gitBranchValid(branch) {
		return nil, 400, errors.New("Invalid GitHub repository or branch")
	}
	head, entries, e := a.fetchGitSnapshot(ctx, repo, branch)
	if e != nil {
		return nil, 502, e
	}
	// New snapshots always use their own virtual namespace. Store only object
	// identities here; content is fetched by immutable Git blob ID on first
	// access. No files belonging to the chat are read, renamed or overwritten.
	manifest := map[string]string{}
	selectable := 0
	hasDir := false
	for _, f := range entries {
		if !sourcePath(f.Path) || strings.Contains(f.Path, "/") {
			continue
		}
		manifest[f.Path] = "" // directory, protected or unsupported
		if sourceFolder(f) {
			hasDir = true
		}
		if sourceBlob(f) && codingPath(f.Path) {
			manifest[f.Path] = f.SHA
			selectable++
		}
	}
	if selectable == 0 && !hasDir {
		return nil, 422, errors.New("No eligible regular files or directories found")
	}
	payload, e := json.Marshal(manifest)
	if e != nil {
		return nil, 500, errors.New("Could not encode Git snapshot")
	}
	if _, e = a.db.Exec(ctx, `INSERT INTO git_workspaces(chat_id,user_id,repo,branch,head,manifest,isolated) VALUES($1,$2,$3,$4,$5,$6,$7)`, c, u.ID, repo, branch, head, payload, true); e != nil {
		return nil, 500, errors.New("Could not save Git snapshot")
	}
	return map[string]any{"repo": repo, "branch": branch, "expected_head": head, "imported": 0, "available": selectable, "skipped": len(entries) - selectable, "isolated": true, "sha": head, "kind": "snapshot", "can_write": a.cfg.gitRepos[repo]}, 201, nil
}
func (a *App) gitBase(ctx context.Context, u user, c string) (gitState, error) {
	s := gitState{ChatID: c}
	var raw []byte
	e := a.db.QueryRow(ctx, `SELECT repo,branch,head,manifest,isolated, workflow_mode,workflow_base,workflow_branches,workflow_pending,workflow_auto_issues,issue_draft FROM git_workspaces WHERE user_id=$1 AND chat_id=$2`, u.ID, c).Scan(&s.Repo, &s.Branch, &s.Head, &raw, &s.Isolated, &s.WorkflowMode, &s.WorkflowBase, &s.WorkflowBranches, &s.WorkflowPending, &s.AutoIssues, &s.IssueDraft)
	if e != nil {
		return s, e
	}
	if !gitRepoValid(s.Repo) || !gitBranchValid(s.Branch) || !gitSHA.MatchString(s.Head) || json.Unmarshal(raw, &s.Manifest) != nil {
		return s, errors.New("GitHub workspace is disabled or unreadable")
	}
	return s, nil
}
func (a *App) previewGit(ctx context.Context, owner, c string, s gitState) (gitStatus, error) {
	out := gitStatus{CanWrite: a.allowGitCommit(s), Repo: s.Repo, Branch: s.Branch, ExpectedHead: s.Head, Changes: []gitChange{}}
	dir := owner + "/" + c
	var entries []fileEntry
	if !s.Isolated {
		var err error
		entries, err = a.fileEntries(dir)
		if err != nil {
			return out, err
		}
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name < entries[j].Name })
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00%s\x00%s\x00%s\x00%s\x00", owner, c, s.Repo, s.Branch, s.Head)
	total := 0
	for _, f := range entries {
		// Legacy flat snapshots predate attachment/source separation. Untracked
		// chat files have no provenance: never propose them for publication.
		if _, tracked := s.Manifest[f.Name]; !tracked {
			continue
		}
		if !sourceVisible(f.Name) {
			out.Changes = append(out.Changes, gitChange{Name: f.Name, Status: "protected"})
			continue
		}
		if f.Size > gitBlobLimit {
			out.Changes = append(out.Changes, gitChange{Name: f.Name, Status: "too_large"})
			continue
		}
		file, _, e := a.openFile(dir, f.Name)
		if e != nil {
			return out, e
		}
		raw, e := io.ReadAll(io.LimitReader(file, gitBlobLimit+1))
		file.Close()
		if e != nil || len(raw) > gitBlobLimit {
			return out, errors.New("Could not read Git workspace snapshot")
		}
		orig, existed := s.Manifest[f.Name]
		if existed && orig == "" {
			out.Changes = append(out.Changes, gitChange{Name: f.Name, Status: "protected"})
			continue
		}
		if existed && orig == blobID(raw) {
			continue
		}
		st := "new"
		if existed {
			st = "modified"
		}
		fmt.Fprintf(h, "%s\x00%d\x00", f.Name, len(raw))
		h.Write(raw)
		out.Changes = append(out.Changes, gitChange{Name: f.Name, Status: st, data: raw})
		total += len(raw)
		if total > gitImportBudget {
			return out, errors.New("Changed files exceed the Git upload limit")
		}
	}
	rows, e := a.db.Query(ctx, `SELECT e.path,e.base_blob,e.body FROM git_source_edits e JOIN git_workspaces w USING(chat_id) WHERE w.user_id=$1 AND w.chat_id=$2 AND w.head=$3 ORDER BY e.path`, owner, c, s.Head)
	if e != nil {
		return out, e
	}
	defer rows.Close()
	for rows.Next() {
		var name, oid string
		var raw []byte
		if e := rows.Scan(&name, &oid, &raw); e != nil {
			return out, e
		}
		if !sourcePath(name) || (!s.Isolated && !strings.Contains(name, "/")) || (!gitSHA.MatchString(oid) && !(s.Isolated && oid == "")) || !sourceText(raw) {
			return out, errors.New("invalid nested source edit")
		}
		if blobID(raw) == oid {
			continue
		}
		total += len(raw)
		if total > gitImportBudget {
			return out, errors.New("Changed files exceed the Git upload limit")
		}
		fmt.Fprintf(h, "%s\x00%d\x00", name, len(raw))
		h.Write(raw)
		status := "modified"
		if oid == "" {
			status = "new"
		}
		out.Changes = append(out.Changes, gitChange{Name: name, Status: status, data: raw, original: oid})
	}
	if e = rows.Err(); e != nil {
		return out, e
	}

	out.PreviewID = hex.EncodeToString(a.mac("goloom/git-preview/v1:" + hex.EncodeToString(h.Sum(nil))))
	return out, nil
}
func (a *App) gitStatus(w http.ResponseWriter, r *http.Request, u user) {
	c, ok := a.ownsChat(w, r, u)
	if !ok {
		return
	}
	unlock := a.lockWorkspace(c)
	defer unlock()
	s, e := a.gitBase(r.Context(), u, c)
	if e != nil {
		fail(w, 404, "No enabled GitHub workspace snapshot")
		return
	}
	p, e := a.previewGit(r.Context(), u.ID, c, s)
	if e != nil {
		fail(w, 400, e.Error())
		return
	}
	reply(w, 200, p)
}

// Keep the exact human review path available for any newly supported nested write.
func reviewableGitDiff(old, updated []byte) bool {
	return len(old)+len(updated) <= 64<<10 &&
		bytes.Count(old, []byte{'\n'})+bytes.Count(updated, []byte{'\n'}) <= 1500 &&
		utf8.Valid(old) && utf8.Valid(updated) &&
		bytes.IndexByte(old, 0) < 0 && bytes.IndexByte(updated, 0) < 0
}

func (a *App) gitDiff(w http.ResponseWriter, r *http.Request, u user) {
	c, ok := a.ownsChat(w, r, u)
	if !ok {
		return
	}
	n := r.URL.Query().Get("name")
	if !fileName(n) && !sourcePath(n) {
		fail(w, 400, "Invalid file name")
		return
	}
	unlock := a.lockWorkspace(c)
	defer unlock()
	s, e := a.gitBase(r.Context(), u, c)
	if e != nil {
		fail(w, 404, "No enabled GitHub workspace snapshot")
		return
	}
	p, e := a.previewGit(r.Context(), u.ID, c, s)
	if e != nil {
		fail(w, 400, e.Error())
		return
	}
	for _, ch := range p.Changes {
		if ch.Name != n || (ch.Status != "modified" && ch.Status != "new") {
			continue
		}
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		defer cancel()
		diff, err := a.gitChangeDiff(ctx, s, ch)
		if err != nil {
			fail(w, 422, err.Error())
			return
		}
		reply(w, 200, map[string]string{"diff": diff})
		return
	}
	fail(w, 404, "No diff for this file")
}

func (a *App) gitChangeDiff(ctx context.Context, s gitState, ch gitChange) (string, error) {
	var old []byte
	oid := s.Manifest[ch.Name]
	if ch.original != "" {
		oid = ch.original
	}
	from := "a/" + ch.Name
	if ch.Status == "new" {
		from = "/dev/null"
	} else if ch.Status != "modified" || !gitSHA.MatchString(oid) {
		return "", errors.New("No reviewable text diff for this file")
	}
	if oid != "" {
		if err := a.gitPublic(ctx, s.Repo); err != nil {
			return "", err
		}
		var err error
		old, err = a.gitBlob(ctx, s.Repo, oid)
		if err != nil {
			return "", err
		}
	}
	if !reviewableGitDiff(old, ch.data) {
		return "", errors.New("Text diff unavailable for this file")
	}
	diff := gitUnifiedText(old, ch.data, from, "b/"+ch.Name)
	if diff == "" {
		if ch.Status != "new" || len(ch.data) != 0 {
			return "", errors.New("No reviewable text diff for this file")
		}
		// A zero-byte addition changes the tree without any line-level hunk.
		return "diff --git a/" + ch.Name + " b/" + ch.Name + "\nnew file mode 100644\n", nil
	}
	return diff, nil
}

type gitAddition struct {
	Path     string `json:"path"`
	Contents string `json:"contents"`
}

func (a *App) commitGit(ctx context.Context, key string, s gitState, headline string, changes []gitChange) (string, error) {
	if !a.allowGitCommit(s) {
		return "", errors.New("Publication is not enabled for this repository")
	}
	adds := []gitAddition{}
	for _, ch := range changes {
		if ch.Status != "new" && ch.Status != "modified" {
			continue
		}
		adds = append(adds, gitAddition{ch.Name, base64.StdEncoding.EncodeToString(ch.data)})
	}
	if len(adds) == 0 {
		return "", errors.New("No eligible Git changes to commit")
	}
	if e := a.gitPublic(ctx, s.Repo); e != nil {
		return "", e
	}
	const query = `mutation GoLoomCommit($input: CreateCommitOnBranchInput!) { createCommitOnBranch(input: $input) { commit { oid } } }`
	in := map[string]any{"branch": map[string]string{"repositoryNameWithOwner": s.Repo, "branchName": s.Branch}, "expectedHeadOid": s.Head, "message": map[string]string{"headline": headline}, "fileChanges": map[string]any{"additions": adds}}
	request := map[string]any{"query": query, "variables": map[string]any{"input": in}}
	var res struct {
		Errors []json.RawMessage
		Data   struct {
			CreateCommitOnBranch struct{ Commit struct{ OID string } }
		}
	}
	if e := a.gitJSON(ctx, key, "POST", "/graphql", request, &res); e != nil {
		return "", e
	}
	if len(res.Errors) > 0 || !gitSHA.MatchString(res.Data.CreateCommitOnBranch.Commit.OID) {
		return "", errors.New("GitHub rejected the commit (permissions, branch rules, or branch head changed)")
	}
	return res.Data.CreateCommitOnBranch.Commit.OID, nil
}
func (a *App) gitPush(w http.ResponseWriter, r *http.Request, u user) {
	c, ok := a.ownsChat(w, r, u)
	if !ok {
		return
	}
	var in struct {
		Head    string `json:"expected_head"`
		Preview string `json:"preview_id"`
		Message string `json:"message"`
		Confirm bool   `json:"confirm"`
	}
	if !decode(w, r, &in) {
		return
	}
	in.Message = strings.TrimSpace(in.Message)
	if !in.Confirm || !gitSHA.MatchString(in.Head) || len(in.Preview) != 64 || in.Message == "" || len(in.Message) > 120 || strings.IndexFunc(in.Message, unicode.IsControl) >= 0 {
		fail(w, 400, "Review the exact workspace changes, provide a one-line message, and confirm the commit")
		return
	}
	if _, busy := a.chatRuns.LoadOrStore(c, true); busy {
		fail(w, 409, "Chat has a request in progress")
		return
	}
	defer a.chatRuns.Delete(c)
	unlock := a.lockWorkspace(c)
	defer unlock()
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	s, e := a.gitBase(ctx, u, c)
	if e != nil {
		fail(w, 404, "No enabled GitHub workspace snapshot")
		return
	}
	if s.WorkflowMode != "" {
		fail(w, 403, "This workspace uses its per-chat GitHub workflow; use the workflow panel")
		return
	}
	if !a.cfg.gitRepos[s.Repo] {
		fail(w, 403, "This public repository is read-only; publication is not enabled for it")
		return
	}
	p, e := a.previewGit(r.Context(), u.ID, c, s)
	if e != nil {
		fail(w, 400, e.Error())
		return
	}
	if in.Head != s.Head || !hmac.Equal([]byte(in.Preview), []byte(p.PreviewID)) {
		fail(w, 409, "Workspace changed; review a new Git preview")
		return
	}
	key, e := a.gitKey(ctx, u.ID)
	if e != nil || key == "" {
		fail(w, 400, "Configure a GitHub access token to commit")
		return
	}
	// Do not publish bytes that the human review surface cannot display.
	for _, ch := range p.Changes {
		if ch.Status != "new" && ch.Status != "modified" {
			continue
		}
		if _, err := a.gitChangeDiff(ctx, s, ch); err != nil {
			fail(w, 422, err.Error())
			return
		}
	}
	head, e := a.commitGit(ctx, key, s, in.Message, p.Changes)
	if e != nil {
		fail(w, 409, e.Error())
		return
	}
	e = a.saveCommitResult(ctx, u, c, s, p, head)
	if e != nil {
		reply(w, 200, map[string]string{"commit": head, "warning": "GitHub commit succeeded; local snapshot could not be updated. Import into a new workspace."})
		return
	}
	reply(w, 200, map[string]string{"commit": head})
}

func (a *App) saveCommitResult(ctx context.Context, u user, c string, s gitState, p gitStatus, head string) error {
	for _, ch := range p.Changes {
		if !strings.Contains(ch.Name, "/") && (ch.Status == "new" || ch.Status == "modified") {
			s.Manifest[ch.Name] = blobID(ch.data)
		}
	}
	b, _ := json.Marshal(s.Manifest)
	ctxSave, cancelSave := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancelSave()
	tx, e := a.db.Begin(ctxSave)
	if e == nil {
		defer tx.Rollback(ctxSave)
		tag, err := tx.Exec(ctxSave, `UPDATE git_workspaces SET head=$1,manifest=$2 WHERE user_id=$3 AND chat_id=$4 AND head=$5 AND branch=$6`, head, b, u.ID, c, s.Head, s.Branch)
		e = err
		if e == nil && tag.RowsAffected() != 1 {
			e = errors.New("snapshot changed")
		}
		if e == nil {
			_, e = tx.Exec(ctxSave, `DELETE FROM git_source_edits WHERE chat_id=$1`, c)
		}
		if e == nil {
			e = tx.Commit(ctxSave)
		}
	}
	return e
}

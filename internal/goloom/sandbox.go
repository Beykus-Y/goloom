package goloom

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"time"
)

func sandboxClient(socket string) *http.Client {
	t := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "unix", socket)
	}, MaxIdleConns: 2, MaxConnsPerHost: 2, IdleConnTimeout: 15 * time.Second, ResponseHeaderTimeout: 115 * time.Second}
	return &http.Client{Transport: t, Timeout: 120 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

type sandboxRequest struct {
	Tool   string `json:"tool"`
	Source string `json:"source"`
}
type sandboxCloneProof struct {
	SHA256 string `json:"sha256"`
	Commit string `json:"commit"`
	Files  int    `json:"files"`
	Bytes  int    `json:"bytes"`
}

type sandboxResult struct {
	Stdout      string             `json:"stdout"`
	Stderr      string             `json:"stderr"`
	ExitCode    int                `json:"exit_code"`
	Truncated   bool               `json:"truncated"`
	Files       []fileEntry        `json:"changed_files"`
	CloneLoaded *sandboxCloneProof `json:"clone_loaded,omitempty"`
}

func validateSandboxConfig(c Config) error {
	if c.sandboxSocket == "" && c.sandboxToken == "" {
		return nil
	}
	if !filepath.IsAbs(c.sandboxSocket) || len(c.sandboxToken) < 32 || len(c.sandboxToken) > 256 || strings.ContainsAny(c.sandboxToken, "\x00\r\n\t ") {
		return errors.New("Sandbox requires an absolute GOLOOM_SANDBOX_SOCKET and a separate GOLOOM_SANDBOX_TOKEN (32–256 printable characters)")
	}
	return nil
}
func (a *App) sandboxRun(w http.ResponseWriter, r *http.Request, u user) {
	chat, ok := a.ownsChat(w, r, u)
	if !ok {
		return
	}
	if a.sandbox == nil {
		fail(w, 503, "Sandbox is not configured")
		return
	}
	var input sandboxRequest
	if !decode(w, r, &input) {
		return
	}
	if !validSandboxInput(input) {
		fail(w, 400, "Invalid sandbox tool or script")
		return
	}
	if _, loaded := a.chatRuns.LoadOrStore(chat, true); loaded {
		fail(w, 409, "Chat has a request in progress")
		return
	}
	defer a.chatRuns.Delete(chat)
	out, status, e := a.runSandbox(r.Context(), u, chat, input)
	if e != nil {
		fail(w, status, e.Error())
		return
	}
	reply(w, 200, out)
}

func validSandboxInput(input sandboxRequest) bool {
	return (input.Tool == "python_exec" || input.Tool == "bash_exec") && len(strings.TrimSpace(input.Source)) > 0 && len(input.Source) <= 32<<10 && !strings.ContainsRune(input.Source, 0)
}

func (a *App) isolatedSandboxRoot(owner, chat string) (string, error) {
	entries, e := a.fileEntries(owner + "/" + chat)
	if e != nil {
		return "", e
	}
	used := map[string]bool{}
	for _, entry := range entries {
		used[entry.Name] = true
	}
	root := "repo"
	for i := 2; used[root]; i++ {
		root = fmt.Sprintf("repo-%d", i)
	}
	return root, nil
}

func (a *App) runSandbox(ctx context.Context, u user, chat string, input sandboxRequest, expectedRevision ...int64) (sandboxResult, int, error) {
	return a.runSandboxWithClone(ctx, u, chat, input, nil, expectedRevision...)
}

func (a *App) runSandboxWithClone(ctx context.Context, u user, chat string, input sandboxRequest, approvedClone *sandboxCloneProof, expectedRevision ...int64) (sandboxResult, int, error) {
	var out sandboxResult
	if a.sandbox == nil {
		return out, 503, errors.New("Sandbox is not configured")
	}
	if !validSandboxInput(input) || !idValid(u.ID) || !idValid(chat) {
		return out, 400, errors.New("Invalid sandbox tool or script")
	}
	unlock := a.lockWorkspace(chat)
	defer unlock()
	var active bool
	if err := a.db.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM sessions s JOIN users u ON u.id=s.user_id JOIN chats c ON c.user_id=u.id WHERE u.id=$1 AND c.id=$2 AND s.id=$3 AND s.expires_at>clock_timestamp() AND s.generation=u.session_generation AND NOT u.blocked)`, u.ID, chat, u.sessionID).Scan(&active); err != nil || !active {
		return out, 403, errors.New("Sandbox session is no longer authorized")
	}
	if e := a.workspace.MkdirAll(u.ID+"/"+chat, 0700); e != nil {
		return out, 500, errors.New("Could not initialize workspace")
	}
	// Source view is explicitly selected by file_read/file_edit and copied by value into
	// tmpfs. The broker never receives repo credentials, host paths or a host mount.
	p, e := a.sandboxPolicy(ctx, u, chat)
	if e != nil {
		return out, 500, errors.New("Could not verify sandbox preferences")
	}
	if len(expectedRevision) > 0 && p.Revision != expectedRevision[0] {
		return out, 409, errors.New("Sandbox preferences changed; submit the command again")
	}
	clone, e := a.loadRepoClone(ctx, u, chat)
	if e != nil {
		return out, 409, errors.New("Could not load the saved repository checkout; run repo_clone again")
	}
	var cloneProof sandboxCloneProof
	if clone != nil {
		cloneProof = sandboxCloneProof{clone.SHA256, clone.Commit, clone.Files, clone.Bytes}
	}
	if approvedClone != nil && *approvedClone != cloneProof {
		return out, 409, errors.New("Repository checkout changed; submit the command for approval again")
	}
	var files []sandboxSource
	rows, e := a.db.Query(ctx, `SELECT w.repo,w.head,e.path,e.base_blob,e.body,w.isolated FROM git_source_edits e JOIN git_workspaces w USING(chat_id) WHERE w.user_id=$1 AND w.chat_id=$2 ORDER BY e.path`, u.ID, chat)
	if e != nil {
		return out, 500, errors.New("Could not load sandbox source selection")
	}
	defer rows.Close()
	used := 0
	isolatedRoot := ""
	for rows.Next() {
		var isolated bool
		var repo, head, baseBlob string
		var f sandboxSource
		if e := rows.Scan(&repo, &head, &f.Name, &baseBlob, &f.Data, &isolated); e != nil {
			return out, 500, errors.New("Could not load sandbox source selection")
		}
		if !gitRepoValid(repo) {
			return out, 422, errors.New("Invalid sandbox source repository")
		}
		if clone != nil {
			// A checkout tests exactly one Git commit. Never shadow it with
			// older or locally edited sparse selections and claim that SHA.
			if head != clone.Commit || blobID(f.Data) != baseBlob {
				return out, 409, errors.New("The chat has uncommitted changes or selected files from another commit. Test this checkout in a clean chat or commit those changes first.")
			}
			continue
		}
		if isolated {
			if !sourcePath(f.Name) {
				return out, 422, errors.New("Invalid sandbox source path")
			}
			if isolatedRoot == "" {
				isolatedRoot, e = a.isolatedSandboxRoot(u.ID, chat)
				if e != nil {
					return out, 500, errors.New("Could not inspect sandbox namespace")
				}
			}
			f.Name = isolatedRoot + "/" + f.Name
		}
		used += len(f.Data)
		if len(files) >= gitMaxEntries || used > gitImportBudget || !strings.Contains(f.Name, "/") || !sourcePath(f.Name) || !sourceText(f.Data) {
			return out, 422, errors.New("Invalid sandbox source selection")
		}
		files = append(files, f)
	}
	if rows.Err() != nil {
		return out, 500, errors.New("Could not load sandbox source selection")
	}
	rows.Close()
	if !a.pinsMatch(p) {
		return out, 409, errors.New("Catalog changed; reselect the dependencies in sandbox settings before running")
	}
	deps, e := a.sandboxDependencies(ctx, p.sandboxPreferences)
	if e != nil {
		return out, 422, e
	}
	if len(deps) > 0 {
		// Reject namespace collision instead of shadowing or replacing any file.
		entries, e := a.fileEntries(u.ID + "/" + chat)
		if e != nil {
			return out, 500, errors.New("Could not inspect dependency namespace")
		}
		for _, f := range entries {
			if f.Name == artifactDir {
				return out, 409, errors.New("Dependency directory conflicts with a workspace attachment")
			}
		}
		for _, f := range files {
			if strings.HasPrefix(f.Name, artifactDir+"/") {
				return out, 409, errors.New("Dependency directory conflicts with selected sources")
			}
		}
		for _, f := range deps {
			used += len(f.Data)
		}
		if len(files)+len(deps) > gitMaxEntries || used > gitImportBudget {
			return out, 422, errors.New("Combined repository and dependency inputs exceed the sandbox budget")
		}
		files = append(files, deps...)
	}
	// Recheck identity and exact policy after a potentially slow fetch. An
	// interactive decision or previous opt-in must not authorize a changed job.
	var current bool
	if err := a.db.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM sessions s JOIN users u ON u.id=s.user_id JOIN chats c ON c.user_id=u.id WHERE u.id=$1 AND c.id=$2 AND s.id=$3 AND s.expires_at>clock_timestamp() AND s.generation=u.session_generation AND NOT u.blocked AND c.sandbox_pref_revision=$4)`, u.ID, chat, u.sessionID, p.Revision).Scan(&current); err != nil || !current {
		return out, 409, errors.New("Sandbox session or preferences changed; submit the command again")
	}
	payload, e := json.Marshal(struct {
		UserID  string          `json:"user_id"`
		ChatID  string          `json:"chat_id"`
		Sources []sandboxSource `json:"sources,omitempty"`
		Clone   *repoCloneInput `json:"clone,omitempty"`
		sandboxRequest
	}{u.ID, chat, files, clone, input})
	if e != nil {
		return out, 500, errors.New("Could not encode sandbox request")
	}
	request, e := http.NewRequestWithContext(ctx, "POST", "http://sandbox/run", bytes.NewReader(payload))
	if e != nil {
		return out, 500, errors.New("Could not create sandbox request")
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+a.cfg.sandboxToken)
	res, e := a.sandbox.Do(request)
	if e != nil {
		return out, 502, errors.New("Sandbox is unavailable")
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		if res.StatusCode == 409 {
			return out, 409, errors.New("Pinned sandbox image did not confirm the source selection; rebuild the worker image and update the broker image ID")
		}
		if res.StatusCode == 429 || res.StatusCode == 503 {
			return out, res.StatusCode, errors.New("Sandbox is busy or unavailable")
		}
		return out, 502, errors.New("Sandbox could not run script")
	}
	d := json.NewDecoder(io.LimitReader(res.Body, (312<<10)+1))
	if d.Decode(&out) != nil || d.Decode(&struct{}{}) != io.EOF || len(out.Stdout)+len(out.Stderr) > 64<<10 || out.ExitCode < -64 || out.ExitCode > 255 || len(out.Files) > maxFiles {
		return sandboxResult{}, 502, errors.New("Invalid sandbox response")
	}
	if (clone == nil && out.CloneLoaded != nil) || (clone != nil && (out.CloneLoaded == nil || *out.CloneLoaded != cloneProof)) {
		return sandboxResult{}, 409, errors.New("Sandbox did not attest the requested Git checkout; rebuild the worker and broker")
	}
	for _, f := range out.Files {
		if !fileName(f.Name) || f.Size < 0 || f.Size > maxFile {
			return sandboxResult{}, 502, errors.New("Invalid sandbox response")
		}
	}
	if out.Files == nil {
		out.Files = []fileEntry{}
	}
	return out, 200, nil
}

type pendingSandbox struct {
	chat, user, session string
	expires             time.Time
	reply               chan bool
}

func (a *App) sandboxApprove(w http.ResponseWriter, r *http.Request, u user) {
	key := r.PathValue("id")
	item, ok := a.sandboxApprovals.Load(key)
	if !ok {
		fail(w, 404, "Sandbox approval is no longer pending")
		return
	}
	pending := item.(*pendingSandbox)
	if pending.chat != r.PathValue("chat") || pending.user != u.ID || pending.session != u.sessionID || !time.Now().Before(pending.expires) {
		fail(w, 404, "Sandbox approval is no longer pending")
		return
	}
	var input struct {
		Approve *bool `json:"approve"`
	}
	if !decode(w, r, &input) {
		return
	}
	if input.Approve == nil {
		fail(w, 400, "Choose whether to run this script")
		return
	}
	if !a.sandboxApprovals.CompareAndDelete(key, pending) || !time.Now().Before(pending.expires) {
		fail(w, 404, "Sandbox approval is no longer pending")
		return
	}
	pending.reply <- *input.Approve
	w.WriteHeader(http.StatusNoContent)
}

type sandboxEvent struct {
	ID          string             `json:"id"`
	Tool        string             `json:"tool"`
	State       string             `json:"state"`
	Stdout      string             `json:"stdout"`
	Stderr      string             `json:"stderr"`
	ExitCode    *int               `json:"exit_code"`
	Truncated   bool               `json:"truncated"`
	Files       []fileEntry        `json:"files"`
	Error       string             `json:"error,omitempty"`
	CloneLoaded *sandboxCloneProof `json:"clone_loaded,omitempty"`
}

func (a *App) sandboxTool(ctx context.Context, s streamEvent, u user, chat string, t toolCall) (string, []fileEntry) {
	return a.sandboxToolForSkill(ctx, s, u, chat, t, "")
}

func (a *App) sandboxToolForSkill(ctx context.Context, s streamEvent, u user, chat string, t toolCall, skill string) (string, []fileEntry) {
	if a.sandbox == nil || u.sessionID == "" {
		return "Error: sandbox is unavailable", nil
	}
	var args struct {
		Source string `json:"source"`
	}
	d := json.NewDecoder(strings.NewReader(t.Function.Args))
	d.DisallowUnknownFields()
	input := sandboxRequest{Tool: t.Function.Name}
	if d.Decode(&args) != nil || d.Decode(&struct{}{}) != io.EOF {
		return "Error: malformed sandbox arguments", nil
	}
	input.Source = args.Source
	if !validSandboxInput(input) {
		return "Error: invalid or oversized sandbox script", nil
	}
	const wait = 30 * time.Second
	key := id()
	event := sandboxEvent{ID: key, Tool: input.Tool, State: "denied", Files: []fileEntry{}}
	sendResult := func() (string, []fileEntry) {
		if e := s.send("sandbox_result", event); e != nil {
			return "Error: client disconnected", nil
		}
		raw, _ := json.Marshal(event)
		return string(raw), event.Files
	}
	p, err := a.sandboxPolicy(ctx, u, chat)
	if err != nil {
		return "Error: cannot verify chat sandbox policy", nil
	}
	if !a.pinsMatch(p) {
		return "Error: sandbox dependency catalog changed; ask the user to reselect dependencies", nil
	}
	if err = a.validSandboxPrefs(p.sandboxPreferences); err != nil {
		return "Error: " + err.Error(), nil
	}
	meta, err := a.repoCloneMeta(ctx, u, chat)
	if err != nil {
		return "Error: cannot verify repository checkout for approval", nil
	}
	var approvedClone sandboxCloneProof
	approval := map[string]any{"id": key, "tool": input.Tool, "source": input.Source, "network": p.Network, "artifacts": p.Artifacts}
	if meta != nil {
		approvedClone = sandboxCloneProof{meta.SHA256, meta.Commit, meta.Files, meta.Bytes}
		approval["clone"] = approvedClone
	}
	if skill != "" {
		approval["skill"] = skill
	}
	if p.Approval == "auto" {
		if err := s.send("sandbox_auto", approval); err != nil {
			return "Error: could not record automatic sandbox command; no code ran", nil
		}
	} else {
		approval["expires_in_seconds"] = int(wait.Seconds())
		pending := &pendingSandbox{chat: chat, user: u.ID, session: u.sessionID, expires: time.Now().Add(wait), reply: make(chan bool, 1)}
		a.sandboxApprovals.Store(key, pending)
		defer a.sandboxApprovals.Delete(key)
		if e := s.send("sandbox_approval", approval); e != nil {
			return "Error: client disconnected", nil
		}
		timer := time.NewTimer(wait)
		defer timer.Stop()
		heartbeat := time.NewTicker(8 * time.Second)
		defer heartbeat.Stop()
		waiting := true
		for waiting {
			select {
			case <-ctx.Done():
				return "Error: request ended before approval", nil
			case <-timer.C:
				event.Error = "Sandbox approval expired"
				return sendResult()
			case <-heartbeat.C:
				if s.send("status", map[string]string{"name": input.Tool, "state": "waiting"}) != nil {
					return "Error: client disconnected", nil
				}
			case approve := <-pending.reply:
				if !approve || !time.Now().Before(pending.expires) {
					event.Error = "Sandbox execution was not approved"
					return sendResult()
				}
				waiting = false
			}
		}
	}
	if ctx.Err() != nil {
		return "Error: request ended before execution", nil
	}
	out, _, e := a.runSandboxWithClone(ctx, u, chat, input, &approvedClone, p.Revision)
	if e != nil {
		event.State = "failed"
		event.Error = e.Error()
		return sendResult()
	}
	event.State = "completed"
	if out.ExitCode != 0 {
		event.State = "failed"
		event.Error = fmt.Sprintf("Script exited with code %d", out.ExitCode)
	}
	event.Stdout, event.Stderr, event.ExitCode, event.Files, event.Truncated = out.Stdout, out.Stderr, &out.ExitCode, out.Files, out.Truncated
	event.CloneLoaded = out.CloneLoaded
	return sendResult()
}

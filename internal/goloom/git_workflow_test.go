package goloom

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

type workflowUpstream struct {
	mu                                                         sync.Mutex
	t                                                          *testing.T
	repo, head, next, tree, blob, feature, current, defaultRef string
	draft, protected, interrupted                              bool
	mutations, merges, reviews                                 int
}

func (g *workflowUpstream) pull() map[string]any {
	side := func(ref, sha string) any {
		return map[string]any{"ref": ref, "sha": sha, "repo": map[string]string{"full_name": g.repo}}
	}
	return map[string]any{"node_id": "fixturePR", "number": 7, "title": "Add example", "state": "open", "draft": g.draft, "base": side("main", g.head), "head": side(g.feature, g.current)}
}
func (g *workflowUpstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	var in map[string]any
	if r.Method != "GET" {
		if r.Header.Get("Authorization") != "Bearer test-workflow-only" {
			g.t.Error("missing/wrong credential on write")
		}
		if e := json.NewDecoder(r.Body).Decode(&in); e != nil {
			g.t.Error(e)
		}
		g.mutations++
	} else if r.Header.Get("Authorization") != "" {
		g.t.Error("sent token on public read")
	}
	p := strings.TrimPrefix(r.URL.Path, "/repos/"+g.repo)
	ok := func(x any) { reply(w, 200, x) }
	switch {
	case p == "":
		ok(map[string]any{"private": false, "full_name": g.repo, "default_branch": g.defaultRef})
	case strings.HasPrefix(p, "/git/ref/heads/"):
		sh := g.head
		if strings.TrimPrefix(p, "/git/ref/heads/") != "main" {
			sh = g.current
		}
		ok(map[string]any{"object": map[string]string{"sha": sh, "type": "commit"}})
	case p == "/git/refs":
		if g.interrupted {
			w.WriteHeader(503)
			return
		}
		if in["sha"] != g.head {
			g.t.Error("wrong source SHA")
		}
		g.feature = strings.TrimPrefix(in["ref"].(string), "refs/heads/")
		g.current = g.head
		reply(w, 201, map[string]any{"ref": in["ref"], "object": map[string]string{"sha": g.head, "type": "commit"}})
	case strings.HasPrefix(p, "/git/commits/"):
		ok(map[string]any{"tree": map[string]string{"sha": g.tree}})
	case p == "/git/trees/"+g.tree:
		ok(map[string]any{"tree": []any{map[string]any{"path": "README.md", "type": "blob", "mode": "100644", "sha": g.blob, "size": 4}}})
	case p == "/git/blobs/"+g.blob:
		ok(map[string]any{"content": base64.StdEncoding.EncodeToString([]byte("old\n")), "encoding": "base64", "sha": g.blob, "size": 4})
	case p == "/branches":
		ok([]any{map[string]any{"name": "main", "protected": true, "commit": map[string]string{"sha": g.head}}})
	case p == "/branches/"+g.feature:
		if !strings.Contains(r.URL.EscapedPath(), "%2F") {
			g.t.Error("nested branch must be escaped as one parameter")
		}
		ok(map[string]any{"name": g.feature, "protected": g.protected, "commit": map[string]string{"sha": g.current}})
	case p == "/graphql":
		text, _ := in["query"].(string)
		if strings.Contains(text, "markPullRequestReadyForReview") {
			g.draft = false
			ok(map[string]any{"data": map[string]any{"markPullRequestReadyForReview": map[string]any{"pullRequest": map[string]any{"id": "fixturePR", "isDraft": false, "headRefOid": g.current, "baseRefName": "main"}}}})
			return
		}
		input := in["variables"].(map[string]any)["input"].(map[string]any)
		br := input["branch"].(map[string]any)
		if input["expectedHeadOid"] != g.current || br["branchName"] != g.feature || br["repositoryNameWithOwner"] != g.repo {
			g.t.Error("unbound publication")
		}
		additions := input["fileChanges"].(map[string]any)["additions"].([]any)
		if len(additions) != 1 || additions[0].(map[string]any)["path"] != "README.md" || additions[0].(map[string]any)["contents"] != base64.StdEncoding.EncodeToString([]byte("new\n")) {
			g.t.Error("published another diff")
		}
		g.current = g.next
		ok(map[string]any{"data": map[string]any{"createCommitOnBranch": map[string]any{"commit": map[string]string{"oid": g.current}}}})
	case p == "/pulls" && r.Method == "POST":
		if in["draft"] != true || in["base"] != "main" || in["head"] != g.feature {
			g.t.Error("not a scoped draft")
		}
		g.draft = true
		reply(w, 201, g.pull())
	case p == "/pulls":
		ok([]any{g.pull()})
	case p == "/pulls/7":
		ok(g.pull())
	case p == "/pulls/7/files":
		ok([]any{map[string]any{"filename": "README.md", "status": "modified", "additions": 1, "deletions": 1, "patch": "-old\n+new"}})
	case p == "/pulls/7/reviews":
		if in["commit_id"] != g.current || in["event"] != "COMMENT" {
			g.t.Error("unpinned review")
		}
		g.reviews++
		reply(w, 200, map[string]any{"id": 42, "commit_id": g.current})
	case p == "/pulls/7/merge":
		if in["sha"] != g.current {
			g.t.Error("unpinned merge")
		}
		g.merges++
		ok(map[string]any{"merged": true, "sha": strings.Repeat("c", 40)})
	default:
		g.t.Errorf("unexpected upstream %s %s", r.Method, p)
		w.WriteHeader(404)
	}
}
func TestPostgresGitWorkflowEndToEnd(t *testing.T) {
	ctx, db, cfg := accessFixture(t)
	cfg.gitRepos = nil
	a, e := New(ctx, cfg, db)
	if e != nil {
		t.Fatal(e)
	}
	defer a.Close()
	gh := &workflowUpstream{t: t, repo: "fixture/example", head: strings.Repeat("a", 40), next: strings.Repeat("b", 40), tree: strings.Repeat("d", 40), blob: blobID([]byte("old\n")), defaultRef: "main"}
	fixture := httptest.NewServer(gh)
	defer fixture.Close()
	a.client = &http.Client{Transport: fixtureTransport{fixture.URL, fixture.Client()}}
	h := a.Handler()
	auth := apiAccess(t, h, "POST", "/api/auth/register", loginBody("wf@example.test", ""), nil, 201)
	u := parseAccess[user](t, auth)
	ck := auth.Result().Cookies()[0]
	room := parseAccess[chat](t, apiAccess(t, h, "POST", "/api/chats", `{"title":"workflow"}`, ck, 201))
	route := "/api/chats/" + room.ID + "/git"
	feat := branchPrefix(room.ID) + "topic"
	args := func(v any) string { b, _ := json.Marshal(v); return string(b) }
	tool := func(name, arg, contains string) {
		t.Helper()
		got, _ := a.pulseWorkspaceTool(ctx, u, room.ID, pulseFixtureCall(name, arg))
		if !strings.Contains(got, contains) || strings.Contains(got, "test-workflow-only") {
			t.Fatalf("%s %s: %s, expected %s", name, arg, got, contains)
		}
	}
	wf := func(input workflowInput, want string) { t.Helper(); tool("github_sync", args(input), want) }
	web := func(input workflowInput, status int, want string) {
		t.Helper()
		out := apiAccess(t, h, "POST", route+"/workflow", args(input), ck, status)
		if !strings.Contains(out.Body.String(), want) {
			t.Fatalf("%s: %s, expected %s", input.Action, out.Body.String(), want)
		}
	}
	grant := func(mode string, ack bool, status int) {
		t.Helper()
		apiAccess(t, h, "PUT", route+"/workflow", args(workflowGrant{Repo: "FIXTURE/Example", Mode: mode, Confirm: true, Ack: ack}), ck, status)
	}
	apiAccess(t, h, "GET", route+"/workflow", "", ck, 404)
	tool("repo_open", `{"repo":"Fixture/Example","ref":"main"}`, gh.head)
	apiAccess(t, h, "PUT", "/api/git/settings", `{"api_key":"test-workflow-only"}`, ck, 200)
	mk := workflowInput{Action: "create_branch", Branch: feat, Head: gh.head}
	wf(mk, "GRANT_REQUIRED")
	other := apiAccess(t, h, "POST", "/api/auth/register", loginBody("other_wf@example.test", ""), nil, 201)
	apiAccess(t, h, "PUT", route+"/workflow", args(workflowGrant{Repo: gh.repo, Mode: "auto", Confirm: true}), other.Result().Cookies()[0], 404)
	grant("manual", false, 200)
	wf(mk, "HUMAN_CONFIRMATION_REQUIRED")
	grant("auto", false, 200)
	anyUser := mk
	anyUser.Confirm = true
	wf(anyUser, "cannot grant approval")
	anyUser = mk
	anyUser.Branch = "main"
	wf(anyUser, "FEATURE_ONLY")
	anyUser = mk
	anyUser.Branch = "some-other-branch"
	wf(anyUser, "INVALID_BRANCH")
	anyUser = mk
	anyUser.Head = gh.next
	wf(anyUser, "STALE_HEAD")
	wf(workflowInput{Action: "branches"}, "main")
	wf(mk, feat)
	tool("file_edit", `{"path":"@repo/README.md","old_str":"old","new_str":"new"}`, "README.md")
	wf(workflowInput{Action: "switch_branch", Branch: "main", Head: gh.head, Target: gh.head}, "DIRTY_WORKSPACE")
	status := parseAccess[gitStatus](t, apiAccess(t, h, "GET", route+"/status", "", ck, 200))
	if !status.CanWrite || len(status.Changes) != 1 {
		t.Fatal(status)
	}
	push := workflowInput{Action: "push", Head: gh.head, Preview: status.PreviewID, Message: "Fix example"}
	stale := push
	stale.Preview = "stale"
	wf(stale, "STALE_PREVIEW")
	gh.mu.Lock()
	gh.defaultRef = feat
	gh.mu.Unlock()
	wf(push, "FEATURE_ONLY")
	gh.mu.Lock()
	gh.defaultRef = "main"
	gh.protected = true
	gh.mu.Unlock()
	wf(push, "FEATURE_ONLY")
	gh.mu.Lock()
	gh.protected = false
	gh.mu.Unlock()
	wf(push, gh.next)
	wf(push, "STALE_HEAD")
	wf(workflowInput{Action: "open_pr", Head: gh.next, Title: "Add example"}, "/pull/7")
	wf(workflowInput{Action: "prs"}, "Add example")
	wf(workflowInput{Action: "pr_view", Number: 7}, `"can_manage":true`)
	wf(workflowInput{Action: "pr_files", Number: 7, Head: gh.head}, "STALE_PR")
	wf(workflowInput{Action: "pr_files", Number: 7, Head: gh.next}, "+new")
	for _, op := range []string{"merge_pr", "review_pr", "ready_pr"} {
		wf(workflowInput{Action: op, Number: 7, Head: gh.next}, "HUMAN_CONFIRMATION_REQUIRED")
	}
	web(workflowInput{Action: "merge_pr", Number: 7, Confirm: true, Head: gh.next}, 409, "PR_IS_DRAFT")
	web(workflowInput{Action: "ready_pr", Number: 7, Confirm: true, Head: gh.next}, 200, `"draft":false`)
	web(workflowInput{Action: "review_pr", Number: 7, Confirm: true, Head: gh.next, Event: "COMMENT", Body: "Reviewed"}, 200, "review_id")
	web(workflowInput{Action: "merge_pr", Number: 7, Head: gh.head, Confirm: true}, 409, "STALE_PR")
	web(workflowInput{Action: "merge_pr", Number: 7, Head: gh.next, Confirm: true}, 200, `"merged":true`)
	wf(workflowInput{Action: "switch_branch", Branch: "main", Head: gh.next, Target: gh.next}, "STALE_TARGET")
	wf(workflowInput{Action: "switch_branch", Branch: "main", Head: gh.next, Target: gh.head}, gh.head)
	gh.mu.Lock()
	gh.interrupted = true
	gh.mu.Unlock()
	mk.Branch = branchPrefix(room.ID) + "unknown"
	wf(mk, "RECONCILE_FIRST")
	wf(mk, "RECONCILE_FIRST")
	grant("auto", false, 409)
	grant("off", false, 200)
	wf(mk, "GRANT_REQUIRED")
	grant("off", true, 200)
	a.cfg.gitRepos = gitRepos(gh.repo)
	apiAccess(t, h, "POST", route+"/push", args(map[string]any{"expected_head": gh.head, "preview_id": status.PreviewID, "message": "blocked", "confirm": true}), ck, 403)
	gh.mu.Lock()
	defer gh.mu.Unlock()
	if gh.mutations != 7 || gh.reviews != 1 || gh.merges != 1 {
		t.Fatal(fmt.Sprintf("writes=%d reviews=%d merges=%d", gh.mutations, gh.reviews, gh.merges))
	}
}
func TestGitWorkflowDefaultPolicy(t *testing.T) {
	a := &App{}
	s := gitState{ChatID: "123456789", Repo: "owner/repo", Branch: "goloom/12345678/f", WorkflowBase: "main", WorkflowMode: "auto"}
	if a.allowGitCommit(s) {
		t.Fatal("prefix alone permitted write")
	}
	s.WorkflowBranches = []string{s.Branch}
	if !a.allowGitCommit(s) {
		t.Fatal("explicit scoped feature denied")
	}
	a.cfg.gitRepos = gitRepos("other/repo")
	if a.allowGitCommit(s) {
		t.Fatal("server restriction bypass")
	}
}

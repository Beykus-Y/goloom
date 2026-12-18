package goloom

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func pulseFixtureCall(name, args string) toolCall {
	var call toolCall
	call.Function.Name = name
	call.Function.Args = args
	return call
}

func TestPulseWorkspaceLineEditAndLimits(t *testing.T) {
	a := dummy(t)
	u := user{ID: id()}
	chat := id()
	// No repository or external mutation is needed to exercise a workspace edit.
	run := func(name, args string) string {
		result, _ := a.pulseWorkspaceTool(context.Background(), u, chat, pulseFixtureCall(name, args))
		return result
	}
	if got := run("file_edit", `{"path":"fixture.txt","old_str":"","new_str":"a\nb\nc\n"}`); strings.HasPrefix(got, "Error:") {
		t.Fatal(got)
	}
	if got := run("file_read", `{"path":"fixture.txt","start":2,"end":2}`); got != `{"total_lines":3,"start":2,"end":2,"untrusted_file_data":"b","truncated":false}` {
		t.Fatal(got)
	}
	if got := run("file_edit", `{"path":"fixture.txt","old_str":"b","new_str":"edited"}`); strings.HasPrefix(got, "Error:") {
		t.Fatal(got)
	}
	if got := run("file_edit", `{"path":"fixture.txt","old_str":"b","new_str":"retry"}`); !strings.Contains(got, "edit conflict") {
		t.Fatal(got)
	}
	if got := run("file_edit", `{"path":"fixture.txt","old_str":"","new_str":"unsafe overwrite"}`); !strings.Contains(got, "already exists") {
		t.Fatal(got)
	}
	for _, args := range []string{`{"path":"../other","start":1,"end":1}`, `{"path":"fixture.txt","start":1,"end":251}`} {
		if got := run("file_read", args); !strings.HasPrefix(got, "Error:") {
			t.Fatal(got)
		}
	}
}
func TestPulseSandboxExcerptAndScopedLog(t *testing.T) {
	a := dummy(t)
	u := user{ID: id()}
	chat := id()
	out := sandboxEvent{ID: id(), Stdout: strings.Repeat("x", 24<<10), Stderr: "fixture warning", State: "completed"}
	raw, _ := json.Marshal(out)
	short := a.pulseBoundSandbox(u.ID, chat, string(raw))
	if len(short) > pulseToolBudget || !strings.Contains(short, "log_path") || !strings.Contains(short, "fixture warning") {
		t.Fatal(short)
	}
	arg, _ := json.Marshal(map[string]any{"path": ".goloom/logs/" + out.ID + ".log", "start": 3, "end": 4})
	result, _ := a.pulseWorkspaceTool(context.Background(), u, chat, pulseFixtureCall("file_read", string(arg)))
	if !strings.Contains(result, "fixture warning") {
		t.Fatal(result)
	}
	result, _ = a.pulseWorkspaceTool(context.Background(), user{ID: id()}, chat, pulseFixtureCall("file_read", string(arg)))
	if !strings.HasPrefix(result, "Error:") {
		t.Fatal("cross-account log read")
	}
}

func TestPostgresPulseRepoOpenEditAndCIFixture(t *testing.T) {
	ctx, db, cfg := accessFixture(t)
	cfg.gitRepos = nil // Any public GitHub repository is readable without a publication grant.
	a, e := New(ctx, cfg, db)
	if e != nil {
		t.Fatal(e)
	}
	defer a.Close()
	head, tree := strings.Repeat("a", 40), strings.Repeat("b", 40)
	content := []byte("alpha\nbeta\n")
	blob := blobID(content)
	sub := strings.Repeat("c", 40)
	nextHead := strings.Repeat("d", 40)
	var mutations atomic.Int32
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/graphql" && r.Header.Get("Authorization") != "" {
			t.Error("Public reads must never send a stored PAT")
		}
		switch r.URL.Path {
		case "/repos/fixture/private":
			reply(w, 200, map[string]any{"full_name": "Fixture/Private", "private": true})
		case "/repos/fixture/project":
			reply(w, 200, map[string]any{"full_name": "Fixture/Project", "private": false})
		case "/repos/fixture/project/git/ref/heads/main":
			reply(w, 200, map[string]any{"object": map[string]string{"sha": head, "type": "commit"}})
		case "/repos/fixture/project/git/commits/" + head:
			reply(w, 200, map[string]any{"sha": head, "message": "first subject\nnot forwarded", "tree": map[string]string{"sha": tree}, "parents": []any{map[string]string{"sha": sub}}})
		case "/repos/fixture/project/commits":
			if r.URL.Query().Get("sha") != head || r.URL.Query().Get("per_page") != "10" {
				t.Error("unpinned history")
			}
			reply(w, 200, []any{map[string]any{"sha": head, "commit": map[string]string{"message": "first subject\nnot forwarded"}}})
		case "/repos/fixture/project/git/trees/" + tree:
			reply(w, 200, map[string]any{"tree": []map[string]any{{"path": "README.md", "mode": "100644", "type": "blob", "size": len(content), "sha": blob}, {"path": "src", "type": "tree", "mode": "040000", "sha": sub}}})
		case "/repos/fixture/project/git/trees/" + sub:
			reply(w, 200, map[string]any{"tree": []map[string]any{
				{"path": "main.go", "mode": "100644", "type": "blob", "size": len(content), "sha": blob},
				{"path": ".env", "mode": "100644", "type": "blob", "size": len(content), "sha": blob},
				{"path": "escape", "mode": "120000", "type": "blob", "size": len(content), "sha": blob},
				{"path": "module", "mode": "160000", "type": "commit", "sha": head},
			}})
		case "/graphql":
			mutations.Add(1)
			var in struct {
				Variables struct {
					Input struct {
						Expected string                            `json:"expectedHeadOid"`
						Changes  struct{ Additions []gitAddition } `json:"fileChanges"`
					}
				}
			}
			if json.NewDecoder(r.Body).Decode(&in) != nil || r.Method != "POST" || in.Variables.Input.Expected != head || len(in.Variables.Input.Changes.Additions) != 3 {
				t.Error("wrong approved changes")
			}
			expected := map[string]string{"new.txt": "y\n", "README.md": "alpha\nchanged\n", "src/main.go": "alpha\nnested edit\n"}
			for _, f := range in.Variables.Input.Changes.Additions {
				v, ok := expected[f.Path]
				if !ok || f.Contents != base64.StdEncoding.EncodeToString([]byte(v)) {
					t.Fatalf("unexpected publication path or bytes: %q", f.Path)
				}
				delete(expected, f.Path)
			}
			if len(expected) != 0 {
				t.Error("missing approved source changes")
			}

			reply(w, 200, map[string]any{"data": map[string]any{"createCommitOnBranch": map[string]any{"commit": map[string]any{"oid": nextHead}}}})
		case "/repos/fixture/project/git/blobs/" + blob:
			reply(w, 200, map[string]any{"content": base64.StdEncoding.EncodeToString(content), "sha": blob, "size": len(content), "encoding": "base64"})
		case "/repos/fixture/project/actions/runs":
			if r.Method != "GET" || r.URL.Query().Get("head_sha") != head {
				t.Error("wrong CI revision")
			}
			reply(w, 200, map[string]any{"total_count": 1, "workflow_runs": []map[string]string{{"name": "checks", "status": "completed", "conclusion": "success"}}})
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer fixture.Close()
	a.client = &http.Client{Transport: fixtureTransport{fixture.URL, fixture.Client()}}
	h := a.Handler()
	response := apiAccess(t, h, "POST", "/api/auth/register", loginBody("tester@example.test", ""), nil, 201)
	u := parseAccess[user](t, response)
	ck := response.Result().Cookies()[0]
	room := parseAccess[chat](t, apiAccess(t, h, "POST", "/api/chats", `{"title":"Test coding flow"}`, ck, 201))
	run := func(name, arg string) string {
		t.Helper()
		got, _ := a.pulseWorkspaceTool(ctx, u, room.ID, pulseFixtureCall(name, arg))
		return got
	}
	// Real chat already has attachments, including one named after a tracked file.
	dir := u.ID + "/" + room.ID
	for name, data := range map[string]string{"portrait.png": "private PNG bytes", "README.md": "PRIVATE attachment", "repo": "preserve sandbox namespace collision"} {
		if _, e := a.writeWorkspace(dir, name, strings.NewReader(data), false); e != nil {
			t.Fatal(e)
		}
	}
	profile := parseAccess[gitProfile](t, apiAccess(t, h, "PUT", "/api/git/settings", `{"api_key":"offline-fixture-token"}`, ck, 200))
	if !profile.PublicRead || !profile.Enabled || len(profile.Repos) != 0 || !profile.HasKey {
		t.Fatal(profile)
	}
	if got := run("repo_open", `{"repo":"fixture/private","ref":"main"}`); !strings.Contains(got, "matching public") {
		t.Fatal(got)
	}
	if got := run("repo_open", `{"repo":"fixture/project","ref":"main"}`); !strings.Contains(got, head) || !strings.Contains(got, `"can_write":false`) || !strings.Contains(got, `"tool_path":"@repo/README.md"`) || !strings.Contains(got, `"/workspace/repo-2"`) {
		t.Fatal(got)
	}
	if _, e := a.writeWorkspace(dir, "after.txt", strings.NewReader("private after open"), false); e != nil {
		t.Fatal(e)
	}
	if got := run("github_sync", `{"action":"status"}`); !strings.Contains(got, `"changes":[]`) {
		t.Fatal(got)
	}
	if got := run("file_read", `{"path":"README.md","start":1,"end":1}`); !strings.Contains(got, "PRIVATE attachment") {
		t.Fatal(got)
	}
	if got := run("file_read", `{"path":"@repo/README.md","start":1,"end":2}`); !strings.Contains(got, "beta") || strings.Contains(got, "PRIVATE") {
		t.Fatal(got)
	}
	for _, p := range []string{"@repo/.git/config", "@repo/../../README.md", "@repo/src/escape", "@repo/portrait.png"} {
		if got := run("file_read", fmt.Sprintf(`{"path":%q,"start":1,"end":1}`, p)); !strings.HasPrefix(got, "Error:") {
			t.Fatal(p, got)
		}
	}
	if got := run("repo_open", `{"repo":"fixture/project","ref":"main","path":"src"}`); !strings.Contains(got, "main.go") || strings.Contains(got, ".env") || strings.Contains(got, "escape") || strings.Contains(got, "module") {
		t.Fatal(got)
	}
	if got := run("file_read", `{"path":"src/main.go","start":1,"end":2}`); !strings.Contains(got, "beta") {
		t.Fatal(got)
	}
	if got := run("file_search", `{"path":"src/main.go","query":"bet"}`); !strings.Contains(got, "beta") {
		t.Fatal(got)
	}
	if got := run("apply_diff", `{"path":"src/main.go","patch":"--- a/src/main.go\n+++ b/src/main.go\n@@ -2 +2 @@\n-beta\n+nested edit\n"}`); strings.HasPrefix(got, "Error:") {
		t.Fatal(got)
	}
	if got := run("file_edit", `{"path":"src/main.go","old_str":"beta","new_str":"repeat"}`); !strings.Contains(got, "conflict") {
		t.Fatal(got)
	}
	if got := run("file_read", `{"path":"src/main.go","start":2,"end":2}`); !strings.Contains(got, "nested edit") {
		t.Fatal(got)
	}
	for _, p := range []string{"src/escape", "src/module", "src/.env", "src/../README.md", "src/credentials.json"} {
		if got := run("file_read", fmt.Sprintf(`{"path":%q,"start":1,"end":1}`, p)); !strings.HasPrefix(got, "Error:") {
			t.Fatal(p, got)
		}
	}
	cross, _ := a.pulseWorkspaceTool(ctx, user{ID: id()}, room.ID, pulseFixtureCall("file_read", `{"path":"src/main.go","start":1,"end":2}`))
	if !strings.HasPrefix(cross, "Error:") {
		t.Fatal("cross-account source read")
	}
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Sources []struct {
				Name string
				Data []byte
			}
		}
		if json.NewDecoder(r.Body).Decode(&body) != nil || len(body.Sources) != 2 || body.Sources[0].Name != "repo-2/README.md" || string(body.Sources[0].Data) != string(content) || body.Sources[1].Name != "repo-2/src/main.go" || string(body.Sources[1].Data) != "alpha\nnested edit\n" {
			t.Errorf("wrong sandbox selection: %#v", body)
		}
		reply(w, 200, sandboxResult{ExitCode: 0})
	}))
	defer broker.Close()
	a.sandbox = &http.Client{Transport: fixtureTransport{broker.URL, broker.Client()}}
	route := "/api/chats/" + room.ID
	apiAccess(t, h, "POST", route+"/sandbox", `{"tool":"bash_exec","source":"cat repo-2/src/main.go"}`, ck, 200)
	if diff := apiAccess(t, h, "GET", route+"/git/diff?name=src%2Fmain.go", "", ck, 200).Body.String(); !strings.Contains(diff, "+nested edit") || !strings.Contains(diff, "-beta") {
		t.Fatal(diff)
	}

	if got := run("file_edit", `{"path":"@repo/README.md","old_str":"beta","new_str":"changed"}`); strings.HasPrefix(got, "Error:") {
		t.Fatal(got)
	}
	if got := run("file_read", `{"path":"@repo/README.md","start":2,"end":2}`); !strings.Contains(got, "changed") {
		t.Fatal(got)
	}
	if got := run("github_sync", `{"action":"ci_status"}`); !strings.Contains(got, "success") {
		t.Fatal(got)
	}
	if got := run("github_sync", `{"action":"push"}`); !strings.HasPrefix(got, "Error:") {
		t.Fatal(got)
	}
	for _, step := range []struct{ name, arg, want string }{
		{"file_edit", `{"path":"@repo/new.txt","old_str":"","new_str":"x\n"}`, "new.txt"},
		{"file_read", `{"path":"@repo/new.txt","start":1,"end":1}`, "x"},
		{"file_edit", `{"path":"@repo/new.txt","old_str":"","new_str":"replacement"}`, "already exists"},
		{"file_search", `{"path":"@repo/new.txt","query":"x"}`, "@repo/new.txt"},
		{"apply_diff", `{"path":"@repo/new.txt","patch":"--- a/new.txt\n+++ b/new.txt\n@@ -1 +1 @@\n-x\n+y\n"}`, "new.txt"},
		{"github_sync", `{"action":"diff","path":"@repo/new.txt"}`, "+y"},
		{"repo_open", `{"repo":"fixture/project","ref":"main"}`, "@repo/new.txt"},
		{"file_edit", `{"path":"@repo/README.md","old_str":"","new_str":"do not replace"}`, "already exists"},
		{"file_edit", `{"path":"@repo/src/escape","old_str":"","new_str":"do not replace symlink"}`, "already exists"},
	} {
		got := run(step.name, step.arg)
		if !strings.Contains(got, step.want) {
			t.Fatalf("%s %s => %s, expected %q", step.name, step.arg, got, step.want)
		}
	}
	if mutations.Load() != 0 {
		t.Fatal("model initiated a remote write")
	}
	for _, tc := range []struct{ arg, want string }{
		{`{"action":"log"}`, "first subject"}, {`{"action":"show"}`, sub}, {`{"action":"status"}`, "src/main.go"},
		{`{"action":"diff","path":"src/main.go"}`, "+nested edit"},
		{fmt.Sprintf(`{"action":"show","sha":%q}`, nextHead), "choose a commit returned by log"},
	} {
		got := run("github_sync", tc.arg)
		if !strings.Contains(got, tc.want) || strings.Contains(got, "not forwarded") {
			t.Fatal(tc.arg, got)
		}
	}
	status := parseAccess[gitStatus](t, apiAccess(t, h, "GET", route+"/git/status", "", ck, 200))
	if len(status.Changes) != 3 || status.Changes[2].Name != "src/main.go" || status.Changes[1].Status != "new" {
		t.Fatal(status)
	}
	body := fmt.Sprintf(`{"expected_head":%q,"preview_id":%q,"message":"explicit fixture","confirm":true}`, head, status.PreviewID)
	apiAccess(t, h, "POST", route+"/git/push", body, ck, 403)
	if mutations.Load() != 0 || status.CanWrite {
		t.Fatal("unlisted public repository writable")
	}
	a.cfg.gitRepos = gitRepos("fixture/project") // explicitly enable this repo for the following write.
	apiAccess(t, h, "POST", route+"/git/push", body, ck, 200)
	if got := apiAccess(t, h, "GET", route+"/files/README.md", "", ck, 200).Body.String(); got != "PRIVATE attachment" {
		t.Fatal("overwritten attachment", got)
	}
	if got := apiAccess(t, h, "GET", route+"/files/portrait.png", "", ck, 200).Body.String(); got != "private PNG bytes" {
		t.Fatal("lost attachment", got)
	}
	if mutations.Load() != 1 {
		t.Fatal("confirmation did not apply exactly once")
	}
	var cached int
	if e := db.QueryRow(ctx, `SELECT count(*) FROM git_source_edits WHERE chat_id=$1`, room.ID).Scan(&cached); e != nil || cached != 0 {
		t.Fatal("source overlay not cleared after confirmed push")
	}

}

func TestNestedGitEditMustFitReview(t *testing.T) {
	exact := []byte(strings.Repeat("x", 32<<10))
	if !nestedEditReviewable(exact) || !reviewableGitDiff(exact, exact) {
		t.Fatal("valid boundary rejected")
	}
	tooLarge := append(exact, 'x')
	for _, b := range [][]byte{tooLarge, []byte(strings.Repeat("\n", 751)), []byte("x\x00")} {
		if nestedEditReviewable(b) {
			t.Fatal("unreviewable nested edit accepted")
		}
	}
	if reviewableGitDiff(tooLarge, tooLarge) {
		t.Fatal("oversized comparison accepted")
	}
}

func TestPublicGitRepositoryRejectsTraversalSegmentsNotRegularNames(t *testing.T) {
	if !gitRepoValid("example/tool..kit") {
		t.Fatal("over-restricted public repository name")
	}
	for _, bad := range []string{"example/..", "example/.", "example/a/../b", "example/%2e%2e"} {
		if gitRepoValid(bad) {
			t.Fatalf("invalid repository name accepted: %s", bad)
		}
	}
}

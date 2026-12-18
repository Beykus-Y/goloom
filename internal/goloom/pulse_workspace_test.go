package goloom

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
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
	cfg.gitRepos = gitRepos("fixture/project")
	a, e := New(ctx, cfg, db)
	if e != nil {
		t.Fatal(e)
	}
	defer a.Close()
	head, tree := strings.Repeat("a", 40), strings.Repeat("b", 40)
	content := []byte("alpha\nbeta\n")
	blob := blobID(content)
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/fixture/project":
			reply(w, 200, map[string]any{"full_name": "Fixture/Project", "private": false})
		case "/repos/fixture/project/git/ref/heads/main":
			reply(w, 200, map[string]any{"object": map[string]string{"sha": head, "type": "commit"}})
		case "/repos/fixture/project/git/commits/" + head:
			reply(w, 200, map[string]any{"tree": map[string]string{"sha": tree}})
		case "/repos/fixture/project/git/trees/" + tree:
			reply(w, 200, map[string]any{"tree": []map[string]any{{"path": "README.md", "mode": "100644", "type": "blob", "size": len(content), "sha": blob}}})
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
	if got := run("repo_open", `{"repo":"fixture/project","ref":"main"}`); !strings.Contains(got, head) {
		t.Fatal(got)
	}
	if got := run("file_edit", `{"path":"README.md","old_str":"beta","new_str":"changed"}`); strings.HasPrefix(got, "Error:") {
		t.Fatal(got)
	}
	if got := run("file_read", `{"path":"README.md","start":2,"end":2}`); !strings.Contains(got, "changed") {
		t.Fatal(got)
	}
	if got := run("github_sync", `{"action":"ci_status"}`); !strings.Contains(got, "success") {
		t.Fatal(got)
	}
	if got := run("github_sync", `{"action":"push"}`); !strings.HasPrefix(got, "Error:") {
		t.Fatal(got)
	}
}

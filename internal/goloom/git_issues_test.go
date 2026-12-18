package goloom

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestPostgresIssuesWorkflow(t *testing.T) {
	ctx, db, cfg := accessFixture(t)
	cfg.gitRepos = nil
	a, e := New(ctx, cfg, db)
	if e != nil {
		t.Fatal(e)
	}
	defer a.Close()
	const repo = "fixture/example"
	const apiRepo = gitHost + "/repos/" + repo
	const token = "test-fixture-issues"
	gh := &workflowUpstream{t: t, repo: repo, head: strings.Repeat("a", 40), tree: strings.Repeat("d", 40), blob: blobID([]byte("old\n")), defaultRef: "main"}
	row := func(n int, pr bool) map[string]any {
		o := map[string]any{"repository_url": apiRepo, "number": n, "title": "Fix fixture", "body": "hello fixture", "state": "open"}
		if pr {
			o["pull_request"] = map[string]any{"url": "fixture"}
		}
		return o
	}
	var posts atomic.Int32
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		prefix := "/repos/" + repo + "/issues"
		if !strings.HasPrefix(r.URL.Path, prefix) {
			gh.ServeHTTP(w, r)
			return
		}
		switch r.Method {
		case "GET":
			if r.Header.Get("Authorization") != "" {
				t.Error("credential on public read")
			}
			switch r.URL.Path {
			case prefix:
				rows := []any{row(2, false)}
				for n := 3; n < 27; n++ {
					rows = append(rows, row(n, true))
				}
				reply(w, 200, rows)
			case prefix + "/2":
				reply(w, 200, row(2, false))
			case prefix + "/3":
				reply(w, 200, row(3, true))
			default:
				t.Errorf("bad read %s", r.URL.Path)
				w.WriteHeader(404)
			}
		case "POST":
			posts.Add(1)
			if r.URL.Path != prefix || r.Header.Get("Authorization") != "Bearer "+token {
				t.Error("wrong credential or repo")
				w.WriteHeader(403)
				return
			}
			var in map[string]any
			if json.NewDecoder(r.Body).Decode(&in) != nil || len(in) != 2 {
				t.Error("invalid issue payload")
				w.WriteHeader(400)
				return
			}
			switch in["title"] {
			case "No permission":
				w.WriteHeader(403)
			case "Ambiguous":
				w.WriteHeader(504)
			default:
				if in["title"] != "Fix fixture" || in["body"] != "Details" {
					t.Errorf("unexpected payload: %#v", in)
				}
				reply(w, 201, row(9, false))
			}
		default:
			t.Errorf("bad method %s", r.Method)
			w.WriteHeader(404)
		}
	}))
	defer fixture.Close()
	a.client = &http.Client{Transport: fixtureTransport{fixture.URL, fixture.Client()}}
	h := a.Handler()
	auth := apiAccess(t, h, "POST", "/api/auth/register", loginBody("issues@example.test", ""), nil, 201)
	u := parseAccess[user](t, auth)
	ck := auth.Result().Cookies()[0]
	room := parseAccess[chat](t, apiAccess(t, h, "POST", "/api/chats", `{"title":"Issues"}`, ck, 201))
	path := "/api/chats/" + room.ID + "/git/workflow"
	args := func(v any) string { b, _ := json.Marshal(v); return string(b) }
	tool := func(name, arg, expected string) string {
		t.Helper()
		got, _ := a.pulseWorkspaceTool(ctx, u, room.ID, pulseFixtureCall(name, arg))
		if !strings.Contains(got, expected) || strings.Contains(got, token) {
			t.Fatalf("%s wanted %q, got %q", name, expected, got)
		}
		return got
	}
	wf := func(in workflowInput, expected string) string {
		t.Helper()
		return tool("github_sync", args(in), expected)
	}
	create := workflowInput{Action: "create_issue", Title: "Fix fixture", Body: "Details", Head: gh.head}
	grant := func(mode string, auto bool) {
		t.Helper()
		apiAccess(t, h, "PUT", path, args(workflowGrant{Repo: repo, Mode: mode, Confirm: true, AutoIssues: auto}), ck, 200)
	}
	web := func(in workflowInput, status int, want string) {
		t.Helper()
		out := apiAccess(t, h, "POST", path, args(in), ck, status)
		if !strings.Contains(out.Body.String(), want) || strings.Contains(out.Body.String(), token) {
			t.Fatal(out.Body.String())
		}
	}
	wf(create, "NO_SNAPSHOT")
	tool("repo_open", `{"repo":"Fixture/Example","ref":"main"}`, gh.head)
	v := wf(workflowInput{Action: "issues"}, `"may_have_more":true`)
	if strings.Count(v, "/issues/") != 1 {
		t.Fatal("PR listed as issue: ", v)
	}
	wf(workflowInput{Action: "issue_view", Number: 2}, "hello fixture")
	wf(workflowInput{Action: "issue_view", Number: 3}, "IS_PULL_REQUEST")
	wf(create, "GRANT_REQUIRED")
	other := apiAccess(t, h, "POST", "/api/auth/register", loginBody("other_issue@example.test", ""), nil, 201)
	apiAccess(t, h, "PUT", path, args(workflowGrant{Repo: repo, Mode: "auto", Confirm: true, AutoIssues: true}), other.Result().Cookies()[0], 404)
	apiAccess(t, h, "PUT", path, args(workflowGrant{Repo: "wrong/example", Mode: "auto", Confirm: true, AutoIssues: true}), ck, 400)
	wf(create, "GRANT_REQUIRED")
	grant("auto", true)
	wf(create, "TOKEN_REQUIRED")
	apiAccess(t, h, "PUT", "/api/git/settings", `{"api_key":"test-fixture-issues"}`, ck, 200)
	for _, mode := range []string{"manual", "auto"} {
		grant(mode, false)
		wf(create, `"published":false`)
		wf(create, "needs_confirmation")
		other := create
		other.Title = "Something else"
		wf(other, "DRAFT_PENDING")
		v := wf(workflowInput{Action: "workflow"}, "Fix fixture")
		if strings.Contains(v, token) {
			t.Fatal("secret leaked")
		}
		draft := issueDraft{create.Title, create.Body}
		confirmed := create
		confirmed.Preview = draft.digest()
		web(confirmed, 403, "HUMAN_CONFIRMATION_REQUIRED")
		confirmed.Confirm = true
		wf(confirmed, "cannot grant approval")
		if mode == "manual" {
			stale := confirmed
			stale.Preview = "stale"
			web(stale, 409, "STALE_DRAFT")
			web(confirmed, 200, "https://github.com/"+repo+"/issues/9")
			web(confirmed, 409, "STALE_DRAFT")
		} else {
			web(workflowInput{Action: "discard_issue_draft", Preview: draft.digest(), Confirm: true}, 200, "discarded")
		}
	}
	if posts.Load() != 1 {
		t.Fatalf("expected one manual post: %d", posts.Load())
	}
	grant("auto", true)
	inject := create
	inject.Confirm = true
	wf(inject, "cannot grant approval")
	raw := strings.TrimSuffix(args(create), "}") + `,"repo":"wrong/example"}`
	tool("github_sync", raw, "cannot grant approval")
	stale := create
	stale.Head = strings.Repeat("b", 40)
	wf(stale, "STALE_HEAD")
	wrong := create
	wrong.Title = "bad\nTitle"
	wf(wrong, "INVALID_ISSUE")
	if posts.Load() != 1 {
		t.Fatalf("unauthorized post: %d", posts.Load())
	}
	wf(create, "https://github.com/"+repo+"/issues/9")
	denied := create
	denied.Title = "No permission"
	wf(denied, "HTTP 403")
	a.cfg.gitRepos = gitRepos("wrong/example")
	wf(create, "GRANT_REQUIRED")
	a.cfg.gitRepos = nil
	lost := create
	lost.Title = "Ambiguous"
	wf(lost, "RECONCILE_FIRST")
	wf(lost, "RECONCILE_FIRST")
	if posts.Load() != 4 {
		t.Fatalf("unexpected writes: %d", posts.Load())
	}
}

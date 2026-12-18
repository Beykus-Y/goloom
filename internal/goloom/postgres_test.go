package goloom

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Opt-in only against a disposable PostgreSQL fixture; creates an isolated random schema.
func TestPostgresLocalEndToEnd(t *testing.T) {
	if os.Getenv("GOLOOM_POSTGRES_TEST") != "1" {
		t.Skip("set GOLOOM_POSTGRES_TEST=1 with disposable PostgreSQL connection")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	admin, e := pgxpool.New(ctx, "")
	if e != nil {
		t.Fatal(e)
	}
	defer admin.Close()
	schema := "goloomtest_" + id()
	if _, e = admin.Exec(ctx, "CREATE SCHEMA "+schema); e != nil {
		t.Fatal(e)
	}
	defer admin.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE")
	cfg, e := pgxpool.ParseConfig("")
	if e != nil {
		t.Fatal(e)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	db, e := pgxpool.NewWithConfig(ctx, cfg)
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	head, tree, newHead := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	oldContent := []byte("original before fix\n")
	blobSHA := blobID(oldContent)
	commits := 0
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		git := r.URL.Path != "/v1/chat/completions"
		if git && ((r.URL.Path == "/graphql" && r.Header.Get("Authorization") != "Bearer golden-git-fixture") || (r.URL.Path != "/graphql" && r.Header.Get("Authorization") != "")) {
			t.Error("wrong Git fixture secret")
		}
		switch r.URL.Path {
		case "/v1/chat/completions":
			if r.Header.Get("Authorization") != "Bearer no-production-key" {
				t.Error("wrong provider fixture secret")
			}
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, `data: {"choices":[{"delta":{"content":"Local PostgreSQL fixture OK"},"finish_reason":"stop"}]}`+"\n\ndata: [DONE]\n\n")
		case "/repos/fixture/approved":
			reply(w, 200, map[string]any{"full_name": "Fixture/Approved", "private": false})
		case "/repos/fixture/approved/git/ref/heads/main":
			reply(w, 200, map[string]any{"object": map[string]string{"sha": head, "type": "commit"}})
		case "/repos/fixture/approved/git/commits/" + head:
			reply(w, 200, map[string]any{"tree": map[string]string{"sha": tree}})
		case "/repos/fixture/approved/git/trees/" + tree:
			reply(w, 200, map[string]any{"truncated": false, "tree": []map[string]any{{"path": "README.md", "mode": "100644", "type": "blob", "size": len(oldContent), "sha": blobSHA}, {"path": "not-followed", "mode": "120000", "type": "blob", "size": 6, "sha": blobSHA}}})
		case "/repos/fixture/approved/git/blobs/" + blobSHA:
			reply(w, 200, map[string]any{"content": base64.StdEncoding.EncodeToString(oldContent), "encoding": "base64", "sha": blobSHA, "size": len(oldContent)})
		case "/graphql":
			if r.Method != "POST" {
				t.Error("wrong GitHub mutation method")
			}
			var x struct {
				Variables struct {
					Input struct {
						ExpectedHeadOID string
						Branch          struct{ RepositoryNameWithOwner, BranchName string }
						FileChanges     struct{ Additions []gitAddition }
					}
				}
			}
			if json.NewDecoder(r.Body).Decode(&x) != nil {
				t.Error("invalid GitHub mutation")
			}
			in := x.Variables.Input
			if in.ExpectedHeadOID != head || in.Branch.RepositoryNameWithOwner != "fixture/approved" || in.Branch.BranchName != "main" || len(in.FileChanges.Additions) != 1 || in.FileChanges.Additions[0].Path != "README.md" || in.FileChanges.Additions[0].Contents != base64.StdEncoding.EncodeToString([]byte("edited after fix\n")) {
				t.Error("wrong preview in mutation")
			}
			commits++
			reply(w, 200, map[string]any{"data": map[string]any{"createCommitOnBranch": map[string]any{"commit": map[string]string{"oid": newHead}}}})
		default:
			t.Errorf("unexpected external request %q", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer stub.Close()
	// Keep provider approval checks exercised while replacing only the HTTP transport in this test.
	cfgApp := Config{Origin: "https://chat.test", work: t.TempDir(), registration: true, encKey: []byte(strings.Repeat("x", 32)), sessionKey: []byte(strings.Repeat("y", 32)), gitRepos: gitRepos("fixture/approved")}
	a, e := New(ctx, cfgApp, db)
	if e != nil {
		t.Fatal(e)
	}
	defer a.Close()
	a.client = &http.Client{Transport: fixtureTransport{stub.URL, stub.Client()}}
	h := a.Handler()
	req := func(method, path, body string, ck *http.Cookie, expect int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", cfgApp.Origin)
		r.Header.Set("X-GoLoom", "1")
		if ck != nil {
			r.AddCookie(ck)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != expect {
			t.Fatalf("%s %s got %d want %d: %s", method, path, w.Code, expect, w.Body.String())
		}
		return w
	}
	req("GET", "/healthz", "", nil, 200)
	ck1 := req("POST", "/api/auth/register", `{"email":"one@example.com","password":"fixture-password-one"}`, nil, 201).Result().Cookies()[0]
	ck2 := req("POST", "/api/auth/register", `{"email":"two@example.com","password":"fixture-password-two"}`, nil, 201).Result().Cookies()[0]
	req("GET", "/api/me", "", ck1, 200)
	req("POST", "/api/auth/login", `{"email":"one@example.com","password":"not-the-right-password"}`, nil, 401)
	req("POST", "/api/auth/login", `{"email":"one@example.com","password":"fixture-password-one"}`, nil, 200)
	var c chat
	if e = json.Unmarshal(req("POST", "/api/chats", `{"title":"fixture"}`, ck1, 201).Body.Bytes(), &c); e != nil {
		t.Fatal(e)
	}
	route := "/api/chats/" + c.ID
	req("GET", route+"/messages", "", ck2, 404)
	req("GET", route+"/files", "", ck2, 404)
	req("PUT", "/api/settings", `{"instructions":"Be concise."}`, ck1, 200)
	req("POST", "/api/memory", `{"content":"Fixture fact."}`, ck1, 201)
	if out := strings.TrimSpace(req("GET", "/api/memory", "", ck2, 200).Body.String()); out != "[]" {
		t.Fatal("cross-owner memory", out)
	}
	// Validate provider form errors and reuse the same write-only storage for Messages API.
	for _, check := range []struct{ body, code string }{
		{`{"name":"Fixture","kind":"anthropic_compatible","base_url":"ftp://fixture.example","model":"offline","api_key":"fixture"}`, "invalid_provider_url"},
		{`{"name":"Fixture","kind":"anthropic_compatible","base_url":"https://[::1]:8080","model":"offline","api_key":"fixture"}`, "provider_host_not_allowed"},
		{`{"name":"Fixture","kind":"anthropic_compatible","base_url":"https://fixture.example","model":"offline"}`, "provider_api_key_required"},
	} {
		got := req("POST", "/api/providers", check.body, ck1, 400).Body.String()
		if !strings.Contains(got, `"code":"`+check.code+`"`) {
			t.Fatal(got)
		}
	}
	var configured provider
	claudeKey := "no-live-claude-test-key"
	saved := req("POST", "/api/providers", `{"name":"Claude fixture","kind":"anthropic_compatible","base_url":"https://fixture.example/gateway","model":"claude-fixture","api_key":"no-live-claude-test-key"}`, ck1, 201).Body.Bytes()
	if e = json.Unmarshal(saved, &configured); e != nil || strings.Contains(string(saved), claudeKey) || configured.URL != "https://fixture.example/gateway/v1" || !configured.HasKey {
		t.Fatal(configured, e)
	}
	var encrypted []byte
	if e = db.QueryRow(ctx, `SELECT secret FROM providers WHERE id=$1`, configured.ID).Scan(&encrypted); e != nil || strings.Contains(string(encrypted), claudeKey) {
		t.Fatal("Anthropic credential stored in cleartext", e)
	}
	req("PUT", "/api/providers/"+configured.ID, `{"name":"Claude switched","kind":"custom","base_url":"https://fixture.example/gateway/v1","model":"claude-fixture"}`, ck1, 400)
	var p provider
	pBody := req("POST", "/api/providers", `{"name":"Fixture","kind":"custom","base_url":"https://fixture.example/v1","model":"offline","api_key":"no-production-key"}`, ck1, 201).Body.Bytes()
	if e = json.Unmarshal(pBody, &p); e != nil || strings.Contains(string(pBody), "no-production-key") {
		t.Fatal(e, "provider exposed credential")
	}
	var blob []byte
	if e = db.QueryRow(ctx, `SELECT secret FROM providers WHERE id=$1`, p.ID).Scan(&blob); e != nil || strings.Contains(string(blob), "no-production-key") {
		t.Fatal(e, "plaintext secret")
	}
	req("DELETE", "/api/providers/"+p.ID, "", ck2, 404)
	stream := req("POST", route+"/messages", fmt.Sprintf(`{"content":"hello","provider_id":%q,"model":"offline"}`, p.ID), ck1, 200).Body.String()
	if !strings.Contains(stream, "event: done") || !strings.Contains(stream, "Local PostgreSQL fixture OK") {
		t.Fatal(stream)
	}
	var msgs []message
	if e = json.Unmarshal(req("GET", route+"/messages", "", ck1, 200).Body.Bytes(), &msgs); e != nil || len(msgs) != 2 || msgs[1].Role != "assistant" {
		t.Fatal(e, msgs)
	}
	var body strings.Builder
	mw := multipart.NewWriter(&body)
	part, _ := mw.CreateFormFile("file", "data.txt")
	io.WriteString(part, "hello workspace")
	mw.Close()
	r := httptest.NewRequest("POST", route+"/files", strings.NewReader(body.String()))
	r.Header.Set("Content-Type", mw.FormDataContentType())
	r.Header.Set("Origin", cfgApp.Origin)
	r.Header.Set("X-GoLoom", "1")
	r.AddCookie(ck1)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 201 {
		t.Fatal(w.Code, w.Body.String())
	}
	if w = req("GET", route+"/files/data.txt", "", ck1, 200); w.Body.String() != "hello workspace" || !strings.HasPrefix(w.Header().Get("Content-Disposition"), "attachment") {
		t.Fatal(w.Body.String())
	}
	req("GET", route+"/files/data.txt", "", ck2, 404)
	cfgBody := req("PUT", "/api/git/settings", `{"api_key":"golden-git-fixture","author_name":"Fixture","author_email":"fixture@example.com"}`, ck1, 200).Body.String()
	if strings.Contains(cfgBody, "golden-git-fixture") || !strings.Contains(cfgBody, `"has_key":true`) {
		t.Fatal("Git credential exposed or lost")
	}
	if strings.Contains(req("GET", "/api/git/settings", "", ck2, 200).Body.String(), `"has_key":true`) {
		t.Fatal("foreign Git credential reused")
	}
	var gitChat chat
	if e = json.Unmarshal(req("POST", "/api/chats", `{"title":"git fixture"}`, ck1, 201).Body.Bytes(), &gitChat); e != nil {
		t.Fatal(e)
	}
	groute := "/api/chats/" + gitChat.ID + "/git"
	req("GET", groute+"/status", "", ck1, 404)
	req("POST", groute+"/import", `{"repo":"../not-valid","branch":"main"}`, ck1, 400)
	req("POST", groute+"/import", `{"repo":"Fixture/Approved","branch":"main"}`, ck1, 201)
	req("GET", groute+"/status", "", ck2, 404)
	req("GET", "/api/chats/"+gitChat.ID+"/files/README.md", "", ck1, 404) // source is not an attachment
	owner := user{ID: strings.SplitN(crossOwnerDir(t, a, ctx, gitChat.ID), "/", 2)[0]}
	read, _ := a.pulseWorkspaceTool(ctx, owner, gitChat.ID, pulseFixtureCall("file_read", `{"path":"@repo/README.md","start":1,"end":10}`))
	if !strings.Contains(read, strings.TrimSpace(string(oldContent))) {
		t.Fatal(read)
	}
	req("GET", "/api/chats/"+gitChat.ID+"/files/not-followed", "", ck1, 404)
	var before gitStatus
	if e = json.Unmarshal(req("GET", groute+"/status", "", ck1, 200).Body.Bytes(), &before); e != nil || len(before.Changes) != 0 {
		t.Fatal(e, before)
	}
	replace, _ := json.Marshal(map[string]string{"path": "@repo/README.md", "old_str": string(oldContent), "new_str": "edited after fix\n"})
	edit, _ := a.pulseWorkspaceTool(ctx, owner, gitChat.ID, pulseFixtureCall("file_edit", string(replace)))
	if strings.HasPrefix(edit, "Error:") {
		t.Fatal(edit)
	}
	if diff := req("GET", groute+"/diff?name=README.md", "", ck1, 200).Body.String(); !strings.Contains(diff, "+edited after fix") {
		t.Fatal(diff)
	}
	var after gitStatus
	if e = json.Unmarshal(req("GET", groute+"/status", "", ck1, 200).Body.Bytes(), &after); e != nil || len(after.Changes) != 1 || after.Changes[0].Status != "modified" {
		t.Fatal(e, after)
	}
	pushBody := func(p gitStatus, confirm bool) string {
		return fmt.Sprintf(`{"expected_head":%q,"preview_id":%q,"message":"Fixture edit","confirm":%t}`, p.ExpectedHead, p.PreviewID, confirm)
	}
	req("POST", groute+"/push", pushBody(after, false), ck1, 400)
	req("POST", groute+"/push", pushBody(before, true), ck1, 409)
	if commits != 0 {
		t.Fatal("unconfirmed or stale Git preview committed")
	}
	if res := req("POST", groute+"/push", pushBody(after, true), ck1, 200).Body.String(); !strings.Contains(res, newHead) || commits != 1 {
		t.Fatal(res, commits)
	}
	req("POST", groute+"/push", pushBody(after, true), ck1, 409)
	req("POST", "/api/auth/logout", "", ck1, 204)
	req("GET", "/api/me", "", ck1, 401)
}

type fixtureTransport struct {
	origin string
	client *http.Client
}

func (t fixtureTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	request, e := http.NewRequestWithContext(r.Context(), r.Method, t.origin+r.URL.RequestURI(), r.Body)
	if e != nil {
		return nil, e
	}
	request.Header = r.Header.Clone()
	return t.client.Do(request)
}

func crossOwnerDir(t *testing.T, a *App, ctx context.Context, chat string) string {
	t.Helper()
	var owner string
	if e := a.db.QueryRow(ctx, `SELECT user_id FROM chats WHERE id=$1`, chat).Scan(&owner); e != nil {
		t.Fatal(e)
	}
	return owner + "/" + chat
}

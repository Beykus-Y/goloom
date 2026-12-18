package goloom

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func accessFixture(t *testing.T) (context.Context, *pgxpool.Pool, Config) {
	t.Helper()
	if os.Getenv("GOLOOM_POSTGRES_TEST") != "1" {
		t.Skip("set GOLOOM_POSTGRES_TEST=1 with disposable PostgreSQL connection")
	}
	// The invite suite hashes several passwords under the race detector.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	t.Cleanup(cancel)
	admin, e := pgxpool.New(ctx, "")
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(admin.Close)
	schema := "goloomtest_" + id()
	if _, e = admin.Exec(ctx, "CREATE SCHEMA "+schema); e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() {
		errCtx, done := context.WithTimeout(context.Background(), 5*time.Second)
		defer done()
		_, _ = admin.Exec(errCtx, "DROP SCHEMA "+schema+" CASCADE")
	})
	c, e := pgxpool.ParseConfig("")
	if e != nil {
		t.Fatal(e)
	}
	c.ConnConfig.RuntimeParams["search_path"] = schema
	db, e := pgxpool.NewWithConfig(ctx, c)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(db.Close)
	cfg := Config{Origin: "https://chat.test", work: t.TempDir(), registration: true, encKey: []byte(strings.Repeat("x", 32)), sessionKey: []byte(strings.Repeat("y", 32))}
	return ctx, db, cfg
}
func apiAccess(t *testing.T, h http.Handler, method, path, body string, ck *http.Cookie, status int) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", "https://chat.test")
	r.Header.Set("X-GoLoom", "1")
	if ck != nil {
		r.AddCookie(ck)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if status != 0 && w.Code != status {
		t.Fatalf("%s %s: got %d want %d: %s", method, path, w.Code, status, w.Body.String())
	}
	return w
}
func parseAccess[V any](t *testing.T, w *httptest.ResponseRecorder) V {
	t.Helper()
	var v V
	if e := json.Unmarshal(w.Body.Bytes(), &v); e != nil {
		t.Fatal(e)
	}
	return v
}
func loginBody(email, invite string) string {
	return fmt.Sprintf(`{"email":%q,"password":"test-password-321","invite_code":%q}`, email, invite)
}

func TestPostgresConcurrentOwnerAndLegacyMigration(t *testing.T) {
	t.Run("concurrent first registration", func(t *testing.T) {
		ctx, db, cfg := accessFixture(t)
		a, e := New(ctx, cfg, db)
		if e != nil {
			t.Fatal(e)
		}
		defer a.Close()
		h := a.Handler()
		responses := make(chan *httptest.ResponseRecorder, 2)
		var wg sync.WaitGroup
		for _, name := range []string{"first@example.test", "second@example.test"} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				responses <- apiAccess(t, h, "POST", "/api/auth/register", loginBody(name, ""), nil, 0)
			}()
		}
		wg.Wait()
		close(responses)
		owners := 0
		for w := range responses {
			if w.Code != 201 {
				t.Fatal(w.Code, w.Body.String())
			}
			if parseAccess[user](t, w).Role == "owner" {
				owners++
			}
		}
		if owners != 1 {
			t.Fatalf("expected one owner, got %d", owners)
		}
	})
	t.Run("legacy ambiguous or explicitly identified", func(t *testing.T) {
		ctx, db, cfg := accessFixture(t)
		if _, e := db.Exec(ctx, `CREATE TABLE users (id text PRIMARY KEY, email text UNIQUE NOT NULL, password_hash bytea NOT NULL, instructions text NOT NULL DEFAULT ''); INSERT INTO users (id,email,password_hash) VALUES ('oldA','old-a@example.test','AB'),('oldB','old-b@example.test','BC');`); e != nil {
			t.Fatal(e)
		}
		if a, e := New(ctx, cfg, db); e != errOwnerMigration {
			if a != nil {
				a.Close()
			}
			t.Fatalf("ambiguous migration did not fail safely: %v", e)
		}
		cfg.ownerEmail = "old-b@example.test"
		a, e := New(ctx, cfg, db)
		if e != nil {
			t.Fatal(e)
		}
		defer a.Close()
		var owner string
		if e = db.QueryRow(ctx, `SELECT email FROM users WHERE role='owner'`).Scan(&owner); e != nil || owner != cfg.ownerEmail {
			t.Fatal(owner, e)
		}
		cfg.ownerEmail = "old-a@example.test"
		other, e := New(ctx, cfg, db)
		if e != nil {
			t.Fatal(e)
		}
		defer other.Close()
		if e = db.QueryRow(ctx, `SELECT email FROM users WHERE role='owner'`).Scan(&owner); e != nil || owner != "old-b@example.test" {
			t.Fatal(owner, e)
		}
	})
}

func TestPostgresAdminInvitesAndProviderGrants(t *testing.T) {
	ctx, db, cfg := accessFixture(t)
	a, e := New(ctx, cfg, db)
	if e != nil {
		t.Fatal(e)
	}
	defer a.Close()
	h := a.Handler()
	a.cfg.registration = false
	apiAccess(t, h, "POST", "/api/auth/register", loginBody("owner@example.test", ""), nil, 403)
	a.cfg.registration = true
	w := apiAccess(t, h, "POST", "/api/auth/register", loginBody("owner@example.test", ""), nil, 201)
	owner := parseAccess[user](t, w)
	oc := w.Result().Cookies()[0]
	if owner.Role != "owner" {
		t.Fatal(owner)
	}
	a.cfg.registration = false
	adminInvite := parseAccess[invite](t, apiAccess(t, h, "POST", "/api/admin/invites", `{"role":"admin","expires_in_hours":24,"max_uses":1}`, oc, 201))
	var hashed []byte
	if !validInviteCode(adminInvite.Code) {
		t.Fatal("missing invitation code")
	}
	if e = db.QueryRow(ctx, `SELECT code_hash FROM invites WHERE id=$1`, adminInvite.ID).Scan(&hashed); e != nil || string(hashed) == adminInvite.Code || len(hashed) != 32 {
		t.Fatal("invite not hashed", e)
	}
	w = apiAccess(t, h, "POST", "/api/auth/register", loginBody("admin@example.test", adminInvite.Code), nil, 201)
	admin := parseAccess[user](t, w)
	ac := w.Result().Cookies()[0]
	if admin.Role != "admin" {
		t.Fatal(admin)
	}
	apiAccess(t, h, "POST", "/api/auth/register", loginBody("intruder@example.test", adminInvite.Code), nil, 403)
	apiAccess(t, h, "PATCH", "/api/admin/users/"+owner.ID, `{"blocked":true}`, ac, 403)
	apiAccess(t, h, "POST", "/api/admin/invites", `{"role":"admin"}`, ac, 403)
	apiAccess(t, h, "GET", "/api/admin/grants", "", ac, 403)
	invalid := parseAccess[invite](t, apiAccess(t, h, "POST", "/api/admin/invites", `{}`, ac, 201))
	apiAccess(t, h, "DELETE", "/api/admin/invites/"+invalid.ID, "", oc, 204)
	apiAccess(t, h, "POST", "/api/auth/register", loginBody("revoked@example.test", invalid.Code), nil, 403)
	expired := parseAccess[invite](t, apiAccess(t, h, "POST", "/api/admin/invites", `{}`, oc, 201))
	if _, e = db.Exec(ctx, `UPDATE invites SET expires_at=now()-interval '1 second' WHERE id=$1`, expired.ID); e != nil {
		t.Fatal(e)
	}
	apiAccess(t, h, "POST", "/api/auth/register", loginBody("expired@example.test", expired.Code), nil, 403)
	candidate := parseAccess[invite](t, apiAccess(t, h, "POST", "/api/admin/invites", `{"role":"user","max_uses":1}`, ac, 201))
	apiAccess(t, h, "POST", "/api/auth/register", loginBody("admin@example.test", candidate.Code), nil, 409)
	w = apiAccess(t, h, "POST", "/api/auth/register", loginBody("user@example.test", candidate.Code), nil, 201)
	member := parseAccess[user](t, w)
	mc := w.Result().Cookies()[0]
	if member.Role != "user" {
		t.Fatal(member)
	}
	rows := parseAccess[[]invite](t, apiAccess(t, h, "GET", "/api/admin/invites", "", oc, 200))
	found := false
	for _, row := range rows {
		if row.Code != "" {
			t.Fatal("invitation code disclosed after creation")
		}
		if row.ID == candidate.ID && row.UsedAt != nil && row.UsedBy != nil && *row.UsedBy == member.ID && row.UsedByEmail != nil && *row.UsedByEmail == member.Email {
			found = true
		}
	}
	if !found {
		t.Fatal("invite not correlated with actual member")
	}

	unlimited := parseAccess[invite](t, apiAccess(t, h, "POST", "/api/admin/invites", `{}`, oc, 201))
	if unlimited.MaxUses != nil || unlimited.ExpiresAt != nil {
		t.Fatal("unlimited invite was capped", unlimited)
	}
	for _, email := range []string{"repeat1@example.test", "repeat2@example.test"} {
		apiAccess(t, h, "POST", "/api/auth/register", loginBody(email, unlimited.Code), nil, 201)
	}
	regs := parseAccess[[]inviteRegistration](t, apiAccess(t, h, "GET", "/api/admin/invites/"+unlimited.ID+"/registrations", "", oc, 200))
	if len(regs) != 2 || regs[0].Email != "repeat2@example.test" || regs[1].Email != "repeat1@example.test" {
		t.Fatal(regs)
	}
	apiAccess(t, h, "DELETE", "/api/admin/invites/"+unlimited.ID, "", oc, 204)
	apiAccess(t, h, "POST", "/api/auth/register", loginBody("after-revoke@example.test", unlimited.Code), nil, 403)
	race := parseAccess[invite](t, apiAccess(t, h, "POST", "/api/admin/invites", `{"max_uses":1}`, oc, 201))
	results := make(chan int, 2)
	var wg sync.WaitGroup
	for _, email := range []string{"race1@example.test", "race2@example.test"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results <- apiAccess(t, h, "POST", "/api/auth/register", loginBody(email, race.Code), nil, 0).Code
		}()
	}
	wg.Wait()
	close(results)
	statusCount := map[int]int{}
	for status := range results {
		statusCount[status]++
	}
	if statusCount[201] != 1 || statusCount[403] != 1 {
		t.Fatal("consumption race bypassed invite limit", statusCount)
	}
	regs = parseAccess[[]inviteRegistration](t, apiAccess(t, h, "GET", "/api/admin/invites/"+race.ID+"/registrations", "", oc, 200))
	if len(regs) != 1 {
		t.Fatal("audit count mismatched", regs)
	}
	apiAccess(t, h, "GET", "/api/admin/users", "", mc, 403)
	apiAccess(t, h, "PATCH", "/api/admin/users/"+member.ID, `{"role":"admin"}`, ac, 403)
	apiAccess(t, h, "POST", "/api/admin/users/"+member.ID+"/reset-sessions", "", ac, 204)
	apiAccess(t, h, "GET", "/api/me", "", mc, 401)
	w = apiAccess(t, h, "POST", "/api/auth/login", loginBody(member.Email, ""), nil, 200)
	mc = w.Result().Cookies()[0]
	apiAccess(t, h, "PATCH", "/api/admin/users/"+member.ID, `{"blocked":true}`, ac, 200)
	apiAccess(t, h, "GET", "/api/me", "", mc, 401)
	apiAccess(t, h, "POST", "/api/auth/login", loginBody(member.Email, ""), nil, 401)
	apiAccess(t, h, "PATCH", "/api/admin/users/"+member.ID, `{"blocked":false}`, ac, 200)
	w = apiAccess(t, h, "POST", "/api/auth/login", loginBody(member.Email, ""), nil, 200)
	mc = w.Result().Cookies()[0]
	p := parseAccess[provider](t, apiAccess(t, h, "POST", "/api/providers", `{"name":"Private provider","kind":"custom","base_url":"https://fixture.example/v1","model":"offline","api_key":"SECRET-provider-fixture"}`, oc, 201))
	if !p.Shareable {
		t.Fatal("owner provider not shareable")
	}
	for _, in := range []string{`{"name":"Personal Coding Plan","kind":"alibaba","model":"offline","api_key":"mode-fixture"}`,
		`{"name":"Personal key used on custom","kind":"custom","base_url":"https://fixture.example/v1","model":"offline","api_key":"sk-sp-fixture"}`} {
		forbidden := parseAccess[provider](t, apiAccess(t, h, "POST", "/api/providers", in, oc, 201))
		if forbidden.Shareable {
			t.Fatal("provider allowed prohibited sharing")
		}
		apiAccess(t, h, "POST", "/api/admin/grants", fmt.Sprintf(`{"provider_id":%q,"user_id":%q}`, forbidden.ID, member.ID), oc, 403)
	}
	gBody := fmt.Sprintf(`{"provider_id":%q,"user_id":%q,"expires_in_hours":24}`, p.ID, member.ID)
	apiAccess(t, h, "POST", "/api/admin/grants", gBody, ac, 403)
	g := parseAccess[grant](t, apiAccess(t, h, "POST", "/api/admin/grants", gBody, oc, 201))
	if !g.Active || g.UserID != member.ID {
		t.Fatal(g)
	}
	apiAccess(t, h, "POST", "/api/admin/grants", gBody, oc, 409)
	views := parseAccess[[]provider](t, apiAccess(t, h, "GET", "/api/providers", "", mc, 200))
	if len(views) != 1 || views[0].ID != g.ID || views[0].URL != "" || views[0].HasKey || !views[0].Shared || views[0].Model != "offline" {
		t.Fatal(views)
	}
	apiAccess(t, h, "DELETE", "/api/providers/"+p.ID, "", mc, 404)
	var calls atomic.Int32
	var revoke atomic.Bool
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Authorization") != "Bearer SECRET-provider-fixture" {
			t.Error("wrong provider key")
		}
		raw, _ := io.ReadAll(r.Body)
		if strings.Contains(string(raw), "SECRET-provider-fixture") || !strings.Contains(string(raw), `"model":"offline"`) {
			t.Error("credential leaked in payload or wrong model")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if revoke.Load() {
			if _, e := db.Exec(ctx, `UPDATE provider_grants SET revoked_at=now() WHERE id=$1`, g.ID); e != nil {
				t.Error(e)
			}
			io.WriteString(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call1","type":"function","function":{"name":"file_list","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`+"\n\ndata: [DONE]\n\n")
			return
		}
		io.WriteString(w, `data: {"choices":[{"delta":{"content":"echo SECRET-provider-"}}]}`+"\n\n")
		io.WriteString(w, `data: {"choices":[{"delta":{"content":"fixture end"},"finish_reason":"stop"}]}`+"\n\ndata: [DONE]\n\n")
	}))
	defer stub.Close()
	a.client = &http.Client{Transport: fixtureTransport{stub.URL, stub.Client()}}
	chat := parseAccess[chat](t, apiAccess(t, h, "POST", "/api/chats", `{"title":"Delegation"}`, mc, 201))
	route := "/api/chats/" + chat.ID + "/messages"
	arg := func(id, model string) string {
		return fmt.Sprintf(`{"content":"hello","provider_id":%q,"model":%q}`, id, model)
	}
	apiAccess(t, h, "POST", route, arg(p.ID, "offline"), mc, 404)
	apiAccess(t, h, "POST", route, arg(g.ID, "unapproved"), mc, 400)
	res := apiAccess(t, h, "POST", route, arg(g.ID, "offline"), mc, 200).Body.String()
	if strings.Contains(res, "SECRET-provider-") || !strings.Contains(res, "[redacted]") || !strings.Contains(res, "event: done") {
		t.Fatal(res)
	}
	revoke.Store(true)
	res = apiAccess(t, h, "POST", route, arg(g.ID, "offline"), mc, 200).Body.String()
	if calls.Load() != 2 || !strings.Contains(res, "authorization is no longer available") {
		t.Fatal(res, calls.Load())
	}
	views = parseAccess[[]provider](t, apiAccess(t, h, "GET", "/api/providers", "", mc, 200))
	if len(views) != 0 {
		t.Fatal("revoked grant still listed")
	}
	g2 := parseAccess[grant](t, apiAccess(t, h, "POST", "/api/admin/grants", gBody, oc, 201))
	apiAccess(t, h, "PUT", "/api/providers/"+p.ID, `{"name":"Edited","kind":"custom","base_url":"https://fixture.example/v1","model":"newmodel","api_key":"NEW-fake-key"}`, oc, 200)
	apiAccess(t, h, "POST", route, arg(g2.ID, "offline"), mc, 404)
	g3 := parseAccess[grant](t, apiAccess(t, h, "POST", "/api/admin/grants", gBody, oc, 201))
	if _, e = db.Exec(ctx, `UPDATE provider_grants SET expires_at=now()-interval '1 second' WHERE id=$1`, g3.ID); e != nil {
		t.Fatal(e)
	}
	apiAccess(t, h, "POST", route, arg(g3.ID, "newmodel"), mc, 404)
	g4 := parseAccess[grant](t, apiAccess(t, h, "POST", "/api/admin/grants", gBody, oc, 201))
	apiAccess(t, h, "DELETE", "/api/admin/grants/"+g4.ID, "", oc, 204)
	apiAccess(t, h, "POST", route, arg(g4.ID, "newmodel"), mc, 404)
	g5 := parseAccess[grant](t, apiAccess(t, h, "POST", "/api/admin/grants", fmt.Sprintf(`{"provider_id":%q,"user_id":%q}`, p.ID, member.ID), oc, 201))
	if g5.ExpiresAt != nil || !g5.Active {
		t.Fatal("grant with no expiry must remain active", g5)
	}

}
func TestAlibabaPlanEndpointApproval(t *testing.T) {
	a := dummy(t)
	if u, e := a.endpoint("alibaba", "https://attacker.example/v1"); e != nil || u != defaults["alibaba"] {
		t.Fatal(u, e)
	}
	for _, v := range []string{"http://192.168.0.5/v1", "https://localhost/v1", "https://coding.dashscope.aliyuncs.com@127.0.0.1/v1", "https://allowed.example/v1?q=secret"} {
		a.cfg.alibabaURL = v
		if _, e := a.endpoint("alibaba", ""); e == nil {
			t.Fatal("malformed override", v)
		}
	}
	for _, v := range []string{"https://coding.dashscope.aliyuncs.com/v1", "https://allowed.example/v1", "http://unapproved.example:8888/v1"} {
		a.cfg.alibabaURL = v
		if u, e := a.endpoint("alibaba", ""); e != nil || u != v {
			t.Fatal(u, e)
		}
	}
}

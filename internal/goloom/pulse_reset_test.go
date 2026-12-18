package goloom

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPostgresPulseResetScopeAndActiveLeases(t *testing.T) {
	ctx, db, cfg := accessFixture(t)
	a, e := New(ctx, cfg, db)
	if e != nil {
		t.Fatal(e)
	}
	defer a.Close()
	h := a.Handler()
	owner, member := parseCookie(t, h, "reset-admin@example.test"), parseCookie(t, h, "reset-user@example.test")
	newChat := func(ck *http.Cookie) chat {
		return parseAccess[chat](t, apiAccess(t, h, "POST", "/api/chats", `{"title":"keep"}`, ck, 201))
	}
	c, d := newChat(member), newChat(member)
	path := "/api/chats/" + c.ID + "/pulse/reset"
	confirm := `{"confirm":true}`
	apiAccess(t, h, "POST", path, confirm, nil, 401)
	apiAccess(t, h, "POST", path, confirm, owner, 404)
	apiAccess(t, h, "POST", path, `{}`, member, 400)
	req := httptest.NewRequest("POST", path, strings.NewReader(confirm))
	req.AddCookie(member)
	req.Header.Set("X-GoLoom", "1")
	req.Header.Set("Origin", "https://wrong.test")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 403 {
		t.Fatal("cross-origin reset allowed", w.Code)
	}
	a.chatRuns.Store(c.ID, true)
	apiAccess(t, h, "POST", path, confirm, member, 409)
	a.chatRuns.Delete(c.ID)
	if _, e = db.Exec(ctx, `INSERT INTO chat_runs(id,chat_id,status,model) VALUES($1,$2,'running','test')`, id(), c.ID); e != nil {
		t.Fatal(e)
	}
	apiAccess(t, h, "POST", path, confirm, member, 409)
	if _, e = db.Exec(ctx, `UPDATE chat_runs SET status='done' WHERE chat_id=$1`, c.ID); e != nil {
		t.Fatal(e)
	}
	if _, e = db.Exec(ctx, `INSERT INTO chat_stream_leases(chat_id,request_id,expires_at) VALUES($1,$2,now()+interval '60 seconds')`, c.ID, id()); e != nil {
		t.Fatal(e)
	}
	apiAccess(t, h, "POST", path, confirm, member, 409)
	if _, e = db.Exec(ctx, `UPDATE chat_stream_leases SET expires_at=now()-interval '1 second' WHERE chat_id=$1`, c.ID); e != nil {
		t.Fatal(e)
	}
	for _, chat := range []string{c.ID, d.ID} {
		if _, e = db.Exec(ctx, `INSERT INTO pulse_session_sync VALUES($1,$2,9,'hash','ack','prompt')`, id(), chat); e != nil {
			t.Fatal(e)
		}
	}
	p := parseAccess[provider](t, apiAccess(t, h, "POST", "/api/providers", `{"name":"Main","kind":"deepseek","model":"standard","api_key":"fixture"}`, member, 201))
	apiAccess(t, h, "PUT", "/api/chats/"+c.ID+"/preferences", fmt.Sprintf(`{"provider_id":%q,"model":"chosen"}`, p.ID), member, 204)
	apiAccess(t, h, "POST", path, confirm, member, 204)
	for _, chat := range []string{c.ID, d.ID} {
		var gen, count int
		if e = db.QueryRow(ctx, `SELECT pulse_generation,(SELECT count(*) FROM pulse_session_sync WHERE chat_id=chats.id) FROM chats WHERE id=$1`, chat).Scan(&gen, &count); e != nil {
			t.Fatal(e)
		}
		if chat == c.ID && (gen != 1 || count != 0) || chat == d.ID && (gen != 0 || count != 1) {
			t.Fatalf("incorrect isolation gen=%d count=%d", gen, count)
		}
	}
	cs := parseAccess[[]chat](t, apiAccess(t, h, "GET", "/api/chats", "", member, 200))
	for _, item := range cs {
		if item.ID == c.ID && (item.Preferences == nil || item.Preferences.Model != "chosen") {
			t.Fatal("lost model")
		}
	}
	for _, label := range []string{"direct", "worker/a"} {
		old := a.pulseSession("u", "c", "p", 1, "m", label)
		if old != a.pulseSession("u", "c", "p", 1, "m", label, 0) || old == a.pulseSession("u", "c", "p", 1, "m", label, 1) {
			t.Fatal("generation derivation", label)
		}
	}
}

package goloom

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestPostgresDurableCloseDeltaAndCold(t *testing.T) {
	ctx, db, cfg := accessFixture(t)
	cfg.pulseSlots = 1
	a, e := New(ctx, cfg, db)
	if e != nil {
		t.Fatal(e)
	}
	defer a.Close()
	var calls atomic.Int32
	var firstSession atomic.Value
	entered, release := make(chan struct{}), make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if len(b) > pulseMaxJSON {
			t.Error("body over budget")
		}
		var req struct {
			Model    string
			Messages []completionMessage
			Tools    []toolSpec
			Sync     pulseWire `json:"goloom_sync"`
		}
		if json.Unmarshal(b, &req) != nil {
			t.Error("bad request")
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("X-GoLoom-Sync", "1")
		n := calls.Add(1)
		last := req.Messages[len(req.Messages)-1].Content
		switch n {
		case 1:
			firstSession.Store(r.Header.Get("X-Session-Id"))
			close(entered)
			<-release
			if req.Sync.Parent != "" || len(req.Tools) == 0 || last != "first user" {
				t.Error("invalid bootstrap")
			}
		case 2, 3:
			if req.Sync.Parent == "" || len(req.Messages) != 1 || len(req.Tools) > 0 || last != map[int32]string{2: "second user", 3: "third user"}[n] {
				t.Errorf("duplicate history or schema on delta #%d", n)
			}
			if n == 3 {
				io.WriteString(w, "data: {\"error\":{\"code\":\"goloom_cold\"}}\n\n")
				return
			}
		case 4:
			if req.Sync.Parent != "" || len(req.Tools) == 0 || len(req.Messages) < 4 || last != "third user" {
				t.Error("cold worker did not receive bootstrap")
			}
		case 5:
			if sid := r.Header.Get("X-Session-Id"); sid == "" || sid == firstSession.Load() || req.Sync.Parent != "" || len(req.Tools) == 0 || len(req.Messages) < 4 || last != "after reset" {
				t.Error("reset did not start a fresh bootstrapped worker")
			}
		default:
			t.Errorf("unexpected model replay %d", n)
		}
		fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ack-%d\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n", n)
	}))
	defer stub.Close()
	a.client = &http.Client{Transport: fixtureTransport{stub.URL, stub.Client()}}
	h := a.Handler()
	cookie := parseCookie(t, h, "owner-run@example.test")
	outsider := parseCookie(t, h, "other-run@example.test")
	p := parseAccess[provider](t, apiAccess(t, h, "POST", "/api/providers", `{"name":"Pulse","kind":"pulse_relay","model":"offline","base_url":"https://pulse.example/v1","api_key":"test-key"}`, cookie, 201))
	c := parseAccess[chat](t, apiAccess(t, h, "POST", "/api/chats", `{"title":"main"}`, cookie, 201))
	otherChat := parseAccess[chat](t, apiAccess(t, h, "POST", "/api/chats", `{"title":"other"}`, cookie, 201))
	path := "/api/chats/" + c.ID + "/runs"
	body := func(s string) string { return fmt.Sprintf(`{"content":%q,"provider_id":%q}`, s, p.ID) }
	// Use a real HTTP connection for the start request and explicitly drop it
	// while the provider remains blocked. Reconnect in a fresh request.
	srv := httptest.NewServer(h)
	defer srv.Close()
	tab, cancel := context.WithCancel(ctx)
	req, _ := http.NewRequestWithContext(tab, "POST", srv.URL+path, strings.NewReader(body("first user")))
	req.AddCookie(cookie)
	req.Header.Set("Origin", cfg.Origin)
	req.Header.Set("X-GoLoom", "1")
	req.Header.Set("Content-Type", "application/json")
	client := srv.Client()
	res, e := client.Do(req)
	if e != nil {
		t.Fatal(e)
	}
	var run runInfo
	if res.StatusCode != 202 || json.NewDecoder(res.Body).Decode(&run) != nil {
		t.Fatal("run creation", res.StatusCode)
	}
	res.Body.Close()
	cancel()
	client.CloseIdleConnections()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("did not start")
	}
	latest := parseAccess[runInfo](t, apiAccess(t, h, "GET", path+"/latest", "", cookie, 200))
	if latest.ID != run.ID || latest.Status != "running" {
		t.Fatal(latest)
	}
	apiAccess(t, h, "GET", path+"/"+run.ID+"/events", "", outsider, 404)
	apiAccess(t, h, "POST", "/api/chats/"+otherChat.ID+"/runs", body("concurrent"), cookie, 429)
	close(release)
	await := func(run runInfo) {
		t.Helper()
		until := time.Now().Add(4 * time.Second)
		for time.Now().Before(until) {
			raw := apiAccess(t, h, "GET", path+"/"+run.ID+"/events?after=0", "", cookie, 200).Body.String()
			var page struct {
				Run    runInfo
				Events []runEventRow
			}
			if json.Unmarshal([]byte(raw), &page) != nil {
				t.Fatal(raw)
			}
			if page.Run.Status == "done" {
				if len(page.Events) < 3 || page.Events[len(page.Events)-1].Name != "done" {
					t.Fatal(raw)
				}
				return
			}
			if page.Run.Status != "running" {
				t.Fatal(raw)
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("run did not complete")
	}
	await(run)
	for _, s := range []string{"second user", "third user"} {
		r := parseAccess[runInfo](t, apiAccess(t, h, "POST", path, body(s), cookie, 202))
		await(r)
	}
	if calls.Load() != 4 {
		t.Fatal("task repeated", calls.Load())
	}
	var count, cursor, latestSeq int64
	if db.QueryRow(ctx, `SELECT count(*),max(seq) FROM messages WHERE chat_id=$1`, c.ID).Scan(&count, &latestSeq) != nil || count != 6 {
		t.Fatal("incorrect history", count)
	}
	if db.QueryRow(ctx, `SELECT last_synced_message_id FROM pulse_session_sync WHERE chat_id=$1`, c.ID).Scan(&cursor) != nil || cursor != latestSeq {
		t.Fatal("cursor did not acknowledge assistant", cursor, latestSeq)
	}
	apiAccess(t, h, "POST", "/api/chats/"+c.ID+"/pulse/reset", `{"confirm":true}`, cookie, 204)
	resetRun := parseAccess[runInfo](t, apiAccess(t, h, "POST", path, body("after reset"), cookie, 202))
	await(resetRun)
	if calls.Load() != 5 {
		t.Fatal("reset replayed a task")
	}
	if err := db.QueryRow(ctx, `SELECT count(*) FROM messages WHERE chat_id=$1`, c.ID).Scan(&count); err != nil || count != 8 {
		t.Fatal("reset damaged history", count, err)
	}

}
func parseCookie(t *testing.T, h http.Handler, email string) *http.Cookie {
	t.Helper()
	return apiAccess(t, h, "POST", "/api/auth/register", loginBody(email, ""), nil, 201).Result().Cookies()[0]
}
func TestPulseInternalExactAndBudget(t *testing.T) {
	a := dummy(t)
	a.cfg.internalPulse = true
	if base, e := a.endpoint(pulseKind, composeRelay); e != nil || base != composeRelay {
		t.Fatal(base, e)
	}
	for _, s := range []string{"http://pulse-relay:8787/v1/other", "http://pulse-relay:8790/v1", "http://postgres:5432/v1", "http://pulse-relay:8787@127.0.0.1/v1"} {
		if _, e := a.endpoint(pulseKind, s); e == nil {
			t.Fatal("private bypass", s)
		}
	}
	if _, e := a.endpoint("custom", composeRelay); e == nil || a.providerClient("custom", composeRelay) != a.client {
		t.Fatal("custom SSRF bypass")
	}
	_, e := a.complete(context.Background(), "https://unused.invalid/v1", "fixture", "model", pulseKind, []completionMessage{{Role: "user", Content: strings.Repeat("X", pulseMaxJSON)}}, nil, id(), func(string) error { return nil })
	if e == nil || !strings.Contains(e.Error(), "64") {
		t.Fatal(e)
	}
}

package goloom

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestPublicProviderURLs(t *testing.T) {
	a := dummy(t)
	for _, raw := range []string{"http://new-provider.example:8181/path", "https://1.1.1.1:8443/v1", "http://[2606:4700:4700::1111]:8080/v1", "https://api.new.example:443", "https://пример.рф/v1"} {
		for _, kind := range []string{"custom", anthropicKind, pulseKind} {
			base, err := a.endpoint(kind, raw)
			if err != nil {
				t.Errorf("%s %s: %v", kind, raw, err)
			}
			if b, e := a.endpoint(kind, base); e != nil || b != base {
				t.Errorf("unstable %q -> %q", base, b)
			}
		}
	}
	for _, raw := range []string{"http://localhost.:9090", "http://x.localhost", "https://computer.local", "http://postgres", "http://[::ffff:127.0.0.1]", "http://[fe80::1%25eth0]", "https://[fd00::4]:9999", "https://169.254.169.254", "http://127.1", "http://2130706433", "https://192.168.9.9:8080", "http://x.example:0", "http://x.example:70000", "https://x.example:", "http://user:passwd@x.example", "gopher://api.example", "https://api.example/v1#", "https://api.example?x=3"} {
		if _, err := approvedEndpoint(raw); err == nil {
			t.Errorf("accepted %q", raw)
		}
	}
	if checkDestination([]netip.Addr{netip.MustParseAddr("1.1.1.1"), netip.MustParseAddr("10.0.0.1")}) != errNonPublic {
		t.Fatal("mixed DNS result accepted")
	}
	client := newPublicClient()
	for _, target := range []string{"http://127.0.0.1:8000", "https://[::1]:8443"} {
		if _, e := client.Get(target); e == nil || !strings.Contains(e.Error(), errNonPublic.Error()) {
			t.Fatal(e)
		}
	}
	if client.CheckRedirect(nil, nil) != http.ErrUseLastResponse {
		t.Fatal("redirect followed")
	}
}

func TestPulseStreamErrorRedaction(t *testing.T) {
	body := strings.NewReader("data: " + `{"error":{"code":"504","message":"private worker data"}}` + "\n\ndata: [DONE]\n\n")
	_, err := readCompletion(body, func(string) error { t.Fatal("unexpected output"); return nil })
	if err == nil || err.Error() != unavailable(504).Error() {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestPulseNamespacesAndCancellation(t *testing.T) {
	a := dummy(t)
	first := a.pulseSession("u", "chat", "p", 1, "m", "worker/a")
	for _, other := range []string{
		a.pulseSession("u2", "chat", "p", 1, "m", "worker/a"), a.pulseSession("u", "chat2", "p", 1, "m", "worker/a"),
		a.pulseSession("u", "chat", "p", 2, "m", "worker/a"), a.pulseSession("u", "chat", "p", 1, "m", "worker/b"),
		a.pulseSession("u", "chat", "p", 1, "m", "direct"), a.pulseSession("u", "chat", "p", 1, "m2", "worker/a"),
	} {
		if first == other {
			t.Fatal("worker session collision")
		}
	}
	if providerShareable(pulseKind, "https://relay.example/v1", "key") {
		t.Fatal("shared Pulse credential")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	closed := make(chan struct{})
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		w.(http.Flusher).Flush()
		cancel()
		select {
		case <-r.Context().Done():
			close(closed)
		case <-time.After(3 * time.Second):
		}
	}))
	defer stub.Close()
	a.client = stub.Client()
	if _, e := a.complete(ctx, stub.URL, "key", "m", pulseKind, nil, nil, first, func(string) error { return nil }); e == nil {
		t.Fatal("canceled response accepted")
	}
	select {
	case <-closed:
	case <-time.After(4 * time.Second):
		t.Fatal("relay connection still open")
	}
}

func TestPostgresPulseDelegation(t *testing.T) {
	ctx, db, cfg := accessFixture(t)
	a, err := New(ctx, cfg, db)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	const key = "pulse-test-key-123456789-abcdefgh"
	const workerModel = "gpt-6.2-astra-ultra"
	var rounds, workerCalls atomic.Int32
	both := make(chan struct{})
	var sessions sync.Map
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		if auth == "Bearer "+key {
			switch r.URL.Path {
			case "/v1/models":
				reply(w, 200, map[string]any{"data": []map[string]string{{"id": workerModel}, {"id": key}}})
				return
			case "/api/console/replenish":
				body, _ := io.ReadAll(r.Body)
				if r.Method != "POST" || string(body) != `{"fill":true}` {
					t.Error("invalid refill")
				}
				io.WriteString(w, `{"ok":true,"count":2,"requested":["private data"]}`)
				return
			case "/metrics":
				io.WriteString(w, `{"service":"pulse-relay","subscriptions":1,"pool":{"warmPoolCount":2,"hotSessionCount":3},"recent":"private telemetry"}`)
				return
			}
		}
		if r.URL.Path != "/v1/chat/completions" {
			t.Error(r.URL.Path)
			w.WriteHeader(404)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		var req struct {
			Model    string
			Messages []completionMessage
			Tools    []toolSpec
		}
		if json.Unmarshal(raw, &req) != nil {
			t.Error("bad request")
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if auth == "Bearer "+key {
			sid := r.Header.Get("X-Session-Id")
			if req.Model != workerModel || sid == "" || len(req.Tools) > 0 || len(req.Messages) != 2 || strings.Contains(string(raw), "private-") {
				t.Error("unexpected worker input")
				return
			}
			name := req.Messages[1].Content
			old, exists := sessions.LoadOrStore(name, sid)
			if old != sid {
				t.Error("lost session")
			}
			n := workerCalls.Add(1)
			if n == 2 {
				close(both)
			}
			select {
			case <-both:
			case <-time.After(3 * time.Second):
				t.Error("workers ran serially")
				return
			}
			if n == 3 && !exists {
				t.Error("expected followup")
			}
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%q},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n", name+" "+key)
			return
		}
		if auth != "Bearer main-secret" || r.Header.Get("X-Session-Id") != "" || strings.Contains(string(raw), key) {
			t.Error("credential isolation failed")
		}
		if req.Tools[len(req.Tools)-1].Function.Name != pulseTool {
			t.Error("missing tool")
		}
		n := rounds.Add(1)
		if n == 2 {
			replies := req.Messages[len(req.Messages)-2:]
			if replies[0].ToolCallID != "a" || replies[1].ToolCallID != "b" || !strings.Contains(replies[0].Content, "one [redacted]") || req.Messages[len(req.Messages)-3].Reasoning != "private-token" {
				t.Error("missing or reordered data")
			}
		}
		if n == 3 {
			io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"final answer\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
			return
		}
		var calls []map[string]any
		for i, name := range []string{"one", "two"} {
			if i == 1 && n == 2 {
				break
			}
			calls = append(calls, map[string]any{"id": string(rune('a' + i)), "type": "function", "index": i, "function": map[string]string{"name": pulseTool, "arguments": fmt.Sprintf(`{"agent":%q,"task":%q}`, name, name)}})
		}
		encoded, _ := json.Marshal(calls)
		fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":%s,\"reasoning_content\":\"private-token\"},\"finish_reason\":\"tool_calls\"}]}\n\ndata: [DONE]\n\n", encoded)
	}))
	defer stub.Close()
	a.client = &http.Client{Transport: fixtureTransport{stub.URL, stub.Client()}}
	h := a.Handler()
	owner := apiAccess(t, h, "POST", "/api/auth/register", loginBody("pulse@example.test", ""), nil, 201).Result().Cookies()[0]
	outsider := apiAccess(t, h, "POST", "/api/auth/register", loginBody("other@example.test", ""), nil, 201).Result().Cookies()[0]
	relay := parseAccess[provider](t, apiAccess(t, h, "POST", "/api/providers", fmt.Sprintf(`{"name":"Pulse","kind":"pulse_relay","model":"gpt-6.2-sol","base_url":"https://pulse.example:8181","api_key":%q}`, key), owner, 201))
	if relay.Shareable || relay.URL != "https://pulse.example:8181/v1" {
		t.Fatal(relay)
	}
	primary := parseAccess[provider](t, apiAccess(t, h, "POST", "/api/providers", `{"name":"Coordinator","kind":"deepseek","model":"offline","api_key":"main-secret"}`, owner, 201))
	status := "/api/providers/" + relay.ID + "/pulse"
	apiAccess(t, h, "GET", status, "", outsider, 404)
	apiAccess(t, h, "POST", status+"/replenish", `{"confirm":true}`, outsider, 404)
	apiAccess(t, h, "POST", status+"/replenish", `{}`, owner, 400)
	refill := apiAccess(t, h, "POST", status+"/replenish", `{"confirm":true}`, owner, 200)
	if strings.TrimSpace(refill.Body.String()) != `{"requested":2}` {
		t.Fatal(refill.Body.String())
	}
	check := apiAccess(t, h, "GET", status, "", owner, 200).Body.String()
	if strings.Contains(check, key) || strings.Contains(check, "private") || !strings.Contains(check, `"warm":2`) {
		t.Fatal(check)
	}
	c := parseAccess[chat](t, apiAccess(t, h, "POST", "/api/chats", `{"title":"Parallel"}`, owner, 201))
	route := "/api/chats/" + c.ID + "/messages"
	send := func(pid, wid string, code int) string {
		return apiAccess(t, h, "POST", route, fmt.Sprintf(`{"content":"private-request","provider_id":%q,"pulse_provider_id":%q,"pulse_model":%q}`, pid, wid, workerModel), owner, code).Body.String()
	}
	send(primary.ID, primary.ID, 400)
	send(relay.ID, relay.ID, 400)
	stream := send(primary.ID, relay.ID, 200)
	if !strings.Contains(stream, "final answer") || strings.Contains(stream, key) || strings.Contains(stream, "private-token") || strings.Count(stream, "event: pulse") != 6 || workerCalls.Load() != 3 {
		t.Fatal(stream)
	}
	one, _ := sessions.Load("one")
	two, _ := sessions.Load("two")
	if one == two {
		t.Fatal("worker identities not isolated")
	}
}

// scripts/tests/pulse.mjs supplies a local, ephemeral Pulse server and key.
// Only this test client is allowed to call loopback.
func TestLocalPulseProtocol(t *testing.T) {
	port, key := os.Getenv("GOLOOM_TEST_PULSE_PORT"), os.Getenv("GOLOOM_TEST_PULSE_KEY")
	if port == "" || key == "" {
		t.Skip("run scripts/tests/pulse.mjs with a local Pulse checkout")
	}
	if n, e := strconv.ParseUint(port, 10, 16); e != nil || n == 0 {
		t.Fatal("bad test port")
	}
	a := dummy(t)
	a.client = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	const model = "gpt-6.2-astra-ultra"
	sid := a.pulseSession("example", "chat", "relay", 1, model, "worker/test")
	for _, prompt := range []string{"first", "followup"} {
		var streamed strings.Builder
		m, err := a.complete(ctx, "http://127.0.0.1:"+port+"/v1", key, model, pulseKind, []completionMessage{{Role: "user", Content: prompt}}, nil, sid, func(s string) error { streamed.WriteString(s); return nil })
		if err != nil || m.Content != "received "+prompt || streamed.String() != m.Content {
			t.Fatal(err, m.Content, streamed.String())
		}
	}

	// A direct chat can use a GoLoom tool and deliver its receipt to the worker.
	a.cfg.skills = "../../skills"
	uid, chatID := id(), id()
	if _, err := a.writeWorkspace(uid+"/"+chatID, "check.txt", strings.NewReader("ok"), false); err != nil {
		t.Fatal(err)
	}
	authorize := func(context.Context) (string, string, string, string, error) {
		return "http://127.0.0.1:" + port + "/v1", key, model, pulseKind, nil
	}
	options := agentOptions{session: a.pulseSession(uid, chatID, "relay", 1, model, "direct")}
	history := []completionMessage{{Role: "user", Content: "Edit check.txt"}}
	recorder := httptest.NewRecorder()
	answer, err := a.runAgent(ctx, newStream(recorder), authorize, user{ID: uid}, chatID, history, options)
	if err != nil || answer != "verified edit" || !strings.Contains(recorder.Body.String(), "apply_diff") || !strings.Contains(recorder.Body.String(), "file_search") || !strings.Contains(recorder.Body.String(), "file_read") {
		t.Fatal(err, answer)
	}
	options.session = a.pulseSession(uid, chatID, "relay", 1, model, "skill-test")
	recorder = httptest.NewRecorder()
	answer, err = a.runAgent(ctx, newStream(recorder), authorize, user{ID: uid}, chatID, []completionMessage{{Role: "user", Content: "Inventory of chat files"}}, options)
	if err != nil || answer != "verified inventory" || !strings.Contains(recorder.Body.String(), "execute_skill") {
		t.Fatal(err, answer)
	}
}

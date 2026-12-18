package goloom

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Beykus-Y/goloom/internal/sandbox"
)

func TestSPARoutesAndMissingAssets(t *testing.T) {
	dir := t.TempDir()
	if e := os.WriteFile(filepath.Join(dir, "index.html"), []byte("GOLOOM-SPA"), 0600); e != nil {
		t.Fatal(e)
	}
	a := &App{cfg: Config{web: dir}}
	h := a.Handler()
	for _, tc := range []struct {
		path string
		code int
	}{
		{"/", 200}, {"/settings", 200}, {"/admin", 200}, {"/chat/" + strings.Repeat("a", 32), 200}, {"/chat/broken", 404}, {"/assets/missing.js", 404}, {"/api/nonexistent", 404}, {"/assets/", 404},
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if w.Code != tc.code || strings.Contains(w.Body.String(), "GOLOOM-SPA") != (tc.code == 200) {
			t.Fatalf("%s: %d %s", tc.path, w.Code, w.Body.String())
		}
	}
}

type sandboxFixtureRunner struct{ calls atomic.Int32 }

func (r *sandboxFixtureRunner) Run(_ context.Context, input sandbox.Input) (sandbox.Result, error) {
	r.calls.Add(1)
	if input.Tool != "python_exec" || input.Source != "print(42)" {
		return sandbox.Result{}, fmt.Errorf("unexpected source")
	}
	return sandbox.Result{Stdout: "42\n", Stderr: "fixture warning\n", Files: []sandbox.File{{Name: "answer.txt", Data: []byte("42\n")}}}, nil
}

func TestPostgresAgentSandboxRequiresExplicitSameSessionApproval(t *testing.T) {
	ctx, db, cfg := accessFixture(t)
	a, e := New(ctx, cfg, db)
	if e != nil {
		t.Fatal(e)
	}
	defer a.Close()
	runner := &sandboxFixtureRunner{}
	token := strings.Repeat("q", 32)
	broker, e := sandbox.New(cfg.work, token, runner)
	if e != nil {
		t.Fatal(e)
	}
	defer broker.Close()
	brokerHTTP := httptest.NewServer(broker)
	defer brokerHTTP.Close()
	a.sandbox = &http.Client{Transport: fixtureTransport{brokerHTTP.URL, brokerHTTP.Client()}}
	a.cfg.sandboxToken = token

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		switch {
		case strings.Contains(string(raw), "Sandbox execution was not approved"):
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Not run\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		case strings.Contains(string(raw), "fixture warning"):
			if !strings.Contains(string(raw), "answer.txt") {
				t.Error("model did not receive sandbox file metadata")
			}
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Done\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		default:
			if !strings.Contains(string(raw), "\"name\":\"python_exec\"") {
				t.Error("model did not receive sandbox tools")
			}
			io.WriteString(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"tool_1","type":"function","function":{"name":"python_exec","arguments":"{\"source\":\"print(42)\"}"}}]},"finish_reason":"tool_calls"}]}`+"\n\ndata: [DONE]\n\n")
		}
	}))
	defer upstream.Close()
	a.client = &http.Client{Transport: fixtureTransport{upstream.URL, upstream.Client()}}
	h := a.Handler()
	srv := httptest.NewServer(h)
	defer srv.Close()
	owner := apiAccess(t, h, "POST", "/api/auth/register", loginBody("approve@example.test", ""), nil, 201).Result().Cookies()[0]
	alt := apiAccess(t, h, "POST", "/api/auth/login", loginBody("approve@example.test", ""), nil, 200).Result().Cookies()[0]
	stranger := apiAccess(t, h, "POST", "/api/auth/register", loginBody("outside@example.test", ""), nil, 201).Result().Cookies()[0]
	p := parseAccess[provider](t, apiAccess(t, h, "POST", "/api/providers", `{"name":"Fixture","kind":"custom","base_url":"https://fixture.example/v1","model":"offline","api_key":"placeholder-fixture-value"}`, owner, 201))

	for _, approved := range []bool{false, true} {
		chat := parseAccess[chat](t, apiAccess(t, h, "POST", "/api/chats", `{"title":"Fixture"}`, owner, 201))
		prefix := "/api/chats/" + chat.ID
		req, e := http.NewRequestWithContext(ctx, "POST", srv.URL+prefix+"/messages", strings.NewReader(fmt.Sprintf(`{"content":"Try Python","provider_id":%q,"model":"offline"}`, p.ID)))
		if e != nil {
			t.Fatal(e)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", cfg.Origin)
		req.Header.Set("X-GoLoom", "1")
		req.AddCookie(owner)
		client := &http.Client{Timeout: 12 * time.Second}
		res, e := client.Do(req)
		if e != nil {
			t.Fatal(e)
		}
		defer res.Body.Close()
		if res.StatusCode != 200 {
			body, _ := io.ReadAll(res.Body)
			t.Fatalf("status %d: %s", res.StatusCode, body)
		}
		scan := bufio.NewScanner(res.Body)
		var event string
		var approvedID string
		var done bool
		for scan.Scan() {
			line := scan.Text()
			if strings.HasPrefix(line, "event: ") {
				event = strings.TrimPrefix(line, "event: ")
				continue
			}
			if !strings.HasPrefix(line, "data: ") {
				continue
			}
			data := []byte(strings.TrimPrefix(line, "data: "))
			switch event {
			case "sandbox_approval":
				var approval struct{ ID, Source string }
				if json.Unmarshal(data, &approval) != nil || approval.Source != "print(42)" || !idValid(approval.ID) || runner.calls.Load() != 0 {
					t.Fatalf("unexpected approval %s", data)
				}
				approvedID = approval.ID
				uri := prefix + "/sandbox-approval/" + approval.ID
				apiAccess(t, h, "POST", uri, `{"approve":true}`, stranger, 404)
				apiAccess(t, h, "POST", uri, `{"approve":true}`, alt, 404)
				answer := fmt.Sprintf(`{"approve":%v}`, approved)
				apiAccess(t, h, "POST", uri, answer, owner, 204)
				apiAccess(t, h, "POST", uri, answer, owner, 404)
			case "sandbox_result":
				var result sandboxEvent
				if json.Unmarshal(data, &result) != nil || result.ID != approvedID {
					t.Fatal(string(data))
				}
				if approved && (result.Stdout != "42\n" || result.Stderr != "fixture warning\n" || len(result.Files) != 1 || result.State != "completed") {
					t.Fatalf("unexpected result %+v", result)
				}
				if !approved && (result.State != "denied" || runner.calls.Load() != 0) {
					t.Fatalf("unexpected result %+v", result)
				}
			case "done":
				done = true
			case "error":
				t.Fatal(string(data))
			}
		}
		if !done || approvedID == "" || scan.Err() != nil {
			t.Fatalf("did not complete: %v", scan.Err())
		}
		msgs := parseAccess[[]message](t, apiAccess(t, h, "GET", prefix+"/messages", "", owner, 200))
		if len(msgs) != 2 {
			t.Fatal(msgs)
		}
		if approved {
			if runner.calls.Load() != 1 || len(msgs[1].Files) != 1 || msgs[1].Files[0].Name != "answer.txt" {
				t.Fatal(msgs)
			}
			if got := apiAccess(t, h, "GET", prefix+"/files/answer.txt", "", owner, 200).Body.String(); got != "42\n" {
				t.Fatal(got)
			}
			apiAccess(t, h, "GET", prefix+"/files/answer.txt", "", stranger, 404)
		} else if len(msgs[1].Files) != 0 {
			t.Fatal(msgs)
		}
	}
}

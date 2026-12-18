package goloom

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func providerError(t *testing.T, err error, want string) {
	t.Helper()
	var p *providerConfigError
	if !errors.As(err, &p) || p.code != want {
		t.Fatalf("got %v, want %s", err, want)
	}
}
func TestAnthropicAndAlibabaEndpoints(t *testing.T) {
	a := dummy(t)
	for raw, want := range map[string]string{
		"": anthropicOfficial, "https://api.anthropic.com": anthropicOfficial, "https://api.anthropic.com/v1/messages/": anthropicOfficial,
		"https://allowed.example/anthropic":  "https://allowed.example/anthropic/v1",
		"https://allowed.example/prefix/v1/": "https://allowed.example/prefix/v1",
	} {
		got, e := a.endpoint(anthropicKind, raw)
		if e != nil || got != want {
			t.Fatal(got, want, e)
		}
		if repeat, e := a.endpoint(anthropicKind, got); e != nil || repeat != got {
			t.Fatal("normalization is not stable", repeat, e)
		}
	}
	for _, raw := range []string{"http://allowed.example/v1", "https://allowed.example:/v1", "https://user@allowed.example/v1", "https://allowed.example/v1#x", "https://allowed.example/..", "https://allowed.example/dir%5Cpath", "https:///v1"} {
		_, e := a.endpoint(anthropicKind, raw)
		providerError(t, e, "invalid_provider_url")
	}
	for _, raw := range []string{"https://unapproved.example/v1", "https://localhost/v1", "https://127.0.0.1/v1"} {
		_, e := a.endpoint(anthropicKind, raw)
		providerError(t, e, "provider_host_not_allowed")
	}
	a.cfg.allowAnyProviderURL = true
	for _, kind := range []string{"custom", anthropicKind} {
		if _, e := a.endpoint(kind, "https://unapproved.example/v1"); e != nil {
			t.Fatal(e)
		}
		_, e := a.endpoint(kind, "https://169.254.169.254/v1")
		providerError(t, e, "provider_host_not_allowed")
		_, e = a.endpoint(kind, "http://unapproved.example/v1")
		providerError(t, e, "invalid_provider_url")
	}
	tr := newPublicClient().Transport.(*http.Transport)
	for _, host := range []string{"127.0.0.1:443", "169.254.169.254:443", "[::1]:443", "100.64.0.1:443"} {
		c, e := tr.DialContext(context.Background(), "tcp", host)
		if e == nil {
			c.Close()
			t.Fatal("private address accepted", host)
		} else if e.Error() != "Non-public destination denied" {
			t.Fatal(e)
		}
	}
	if got, e := a.endpoint("alibaba", "ignored"); e != nil || got != "https://coding-intl.dashscope.aliyuncs.com/v1" {
		t.Fatal(got, e)
	}
	a.cfg.alibabaURL = "https://token-plan.ap-southeast-1.maas.aliyuncs.com/compatible-mode/v1"
	if got, e := a.endpoint("alibaba", ""); e != nil || got != a.cfg.alibabaURL {
		t.Fatal(got, e)
	}
	if providerShareable(anthropicKind, "https://token-plan.ap-southeast-1.maas.aliyuncs.com/apps/anthropic/v1", "dummy") || providerShareable(anthropicKind, anthropicOfficial, "sk-sp-not-shareable") {
		t.Fatal("personal key shared")
	}
}

const anthroStart = `{"type":"message_start","message":{"role":"assistant","content":[]}}`
const anthroStop = `{"type":"message_stop"}`

func anthroFrames(w http.ResponseWriter, events ...string) {
	for _, s := range events {
		var e struct{ Type string }
		_ = json.Unmarshal([]byte(s), &e)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", e.Type, s)
	}
}
func TestAnthropicRealHTTPBoundedToolRoundtrip(t *testing.T) {
	a := dummy(t)
	u, c := user{ID: id()}, id()
	const key = "local-anthropic-key"
	var requests atomic.Int32
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		turn := requests.Add(1)
		if r.URL.Path != "/v1/messages" || r.Header.Get("x-api-key") != key || r.Header.Get("anthropic-version") != "2023-06-01" || r.Header.Get("Authorization") != "" {
			t.Error("wrong Messages endpoint or auth headers")
		}
		var req anthropicPayload
		if e := json.NewDecoder(r.Body).Decode(&req); e != nil {
			t.Error(e)
		}
		if req.System != "system separate" || req.Model != "claude-fixture" || req.MaxTokens <= 0 || !req.Stream || len(req.Tools) == 0 || req.Messages[0].Role != "user" {
			t.Error("wrong Messages request", req)
		}
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		if turn == 1 {
			anthroFrames(w, anthroStart, `{"type":"ping"}`,
				`{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"tool_one","name":"file_write","input":{}}}`,
				`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"name\":\"note.txt\","}}`,
				`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"\"content\":\"hello\"}"}}`,
				`{"type":"content_block_stop","index":0}`,
				`{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"tool_two","name":"file_list","input":{}}}`,
				`{"type":"content_block_stop","index":1}`,
				`{"type":"message_delta","delta":{"stop_reason":"tool_use"}}`, anthroStop)
			return
		}
		if len(req.Messages) != 3 {
			t.Errorf("want 3 messages, got %d", len(req.Messages))
			return
		}
		tools, results := req.Messages[1], req.Messages[2]
		if tools.Role != "assistant" || len(tools.Content) != 2 || tools.Content[0].Type != "tool_use" || tools.Content[0].ID != "tool_one" || !strings.Contains(string(tools.Content[0].Input), "note.txt") {
			t.Error("tool_use not replayed", tools)
		}
		if results.Role != "user" || len(results.Content) != 2 || results.Content[0].Type != "tool_result" || results.Content[0].ToolUseID != "tool_one" || results.Content[1].ToolUseID != "tool_two" || !strings.Contains(results.Content[1].Content, "note.txt") {
			t.Error("tool_result incorrectly batched", results)
		}
		anthroFrames(w, anthroStart,
			`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Saved. local-anthropic-"}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"key hidden."}}`,
			`{"type":"content_block_stop","index":0}`,
			`{"type":"message_delta","delta":{"stop_reason":"end_turn"}}`, anthroStop)
	}))
	defer stub.Close()
	a.client = stub.Client()
	rec := httptest.NewRecorder()
	out, e := a.runAgent(context.Background(), streamEvent{rec}, func(context.Context) (string, string, string, string, error) {
		return stub.URL + "/v1", key, "claude-fixture", anthropicKind, nil
	}, u, c, []completionMessage{{Role: "system", Content: "system separate"}, {Role: "user", Content: "save and list a note"}})
	if e != nil || out != "Saved. [redacted] hidden." || requests.Load() != 2 || strings.Contains(rec.Body.String(), key) {
		t.Fatal(out, e, rec.Body.String())
	}
	if list, e := a.fileEntries(u.ID + "/" + c); e != nil || len(list) != 1 || list[0].Size != 5 {
		t.Fatal(list, e)
	}
}
func TestAnthropicFailClosedOnMalformedAndIncompleteStreams(t *testing.T) {
	for _, events := range [][]string{
		{anthroStart, `{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"tool","name":"file_list","input":{}}}`, `{"type":"content_block_stop","index":0}`, `{"type":"message_delta","delta":{"stop_reason":"tool_use"}}`},
		{anthroStart, `{"type":"content_block_start","index":6,"content_block":{"type":"text","text":""}}`},
		{anthroStart, `{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"tool","name":"file_list","input":[1]}}`, `{"type":"content_block_stop","index":0}`, `{"type":"message_delta","delta":{"stop_reason":"tool_use"}}`, anthroStop},
		{anthroStart, `{"type":"error","error":{"message":"do not echo private gateway response"}}`},
	} {
		rec := httptest.NewRecorder()
		anthroFrames(rec, events...)
		m, e := readAnthropic(rec.Body, func(s string) error { return nil })
		if e == nil || len(m.Calls) != 0 || strings.Contains(e.Error(), "private gateway response") {
			t.Fatal("invalid provider stream accepted", m, e)
		}
	}
}
func TestAnthropicMultilineEventAndIgnoredThinking(t *testing.T) {
	var out strings.Builder
	raw := "event: message_start\ndata: " + anthroStart + "\n\n" +
		"data: {\"type\":\"content_block_start\",\ndata: \"index\":0,\"content_block\":{\"type\":\"thinking\"}}\n\n" +
		"data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"private chain\"}}\n\n" +
		"data: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
		"data: {\"type\":\"content_block_start\",\"index\":1,\"content_block\":{\"type\":\"text\",\"text\":\"hello\"}}\n\n" +
		"data: {\"type\":\"content_block_stop\",\"index\":1}\n\n" +
		"data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"}}\n\n" +
		"data: " + anthroStop + "\n\n"
	m, e := readAnthropic(strings.NewReader(raw), func(s string) error { _, e := io.WriteString(&out, s); return e })
	if e != nil || m.Content != "hello" || out.String() != "hello" {
		t.Fatal(m, out.String(), e)
	}
}

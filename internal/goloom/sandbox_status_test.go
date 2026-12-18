package goloom

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPulseSandboxOffOnOffResendsCapabilities(t *testing.T) {
	a := dummy(t)
	// The same App and chat/worker may outlive broker restarts.
	token := strings.Repeat("x", 32)
	status := http.StatusUnauthorized
	header := ""
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/ready" || r.Method != "GET" || r.Header.Get("Authorization") != "Bearer "+token {
			t.Error("wrong readiness probe")
		}
		w.Header().Set("X-GoLoom-Sandbox", header)
		w.WriteHeader(status)
	}))
	defer h.Close()
	a.cfg.sandboxToken = token
	ctx := context.Background()
	schema := func(want string, ready bool) string {
		t.Helper()
		s := a.checkSandbox(ctx)
		if s.State != want || s.Ready != ready {
			t.Fatalf("status: %+v", s)
		}
		for _, kind := range []string{"pulse", "direct"} {
			tools := a.specs()
			execName := "bash_exec"
			if kind == "pulse" {
				tools = a.pulseWorkspaceSpecs()
				execName = "sandbox_exec"
			}
			var has, diag bool
			out := s.filterTools(tools)
			for _, v := range out {
				has = has || v.Function.Name == execName
				diag = diag || v.Function.Name == "sandbox_status"
			}
			if has != ready || (kind == "pulse" && !diag) {
				t.Fatalf("%s wrong tool set", kind)
			}
		}
		b, _ := json.Marshal(s.filterTools(a.pulseWorkspaceSpecs()))
		return string(b)
	}
	off := schema("disabled", false)
	a.sandbox = &http.Client{Transport: fixtureTransport{h.URL, h.Client()}}
	if off != schema("credentials_mismatch", false) {
		t.Fatal("auth failure advertised exec")
	}
	status = http.StatusNotFound
	if off != schema("incompatible", false) {
		t.Fatal("legacy broker advertised exec")
	}
	status = http.StatusNoContent
	header = "offline-v1"
	if on := schema("ready", true); on == off {
		t.Fatal("unchanged schema on transition")
	}
	h.Close()
	if off != schema("unreachable", false) {
		t.Fatal("stale exec on unreachable broker")
	}
}

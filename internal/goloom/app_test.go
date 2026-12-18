package goloom

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"strings"
	"testing"
	"time"
)

func dummy(t *testing.T) *App {
	t.Helper()
	dir := t.TempDir()
	root, e := os.OpenRoot(dir)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { root.Close() })
	k := []byte(strings.Repeat("x", 32))
	b, e := aes.NewCipher(k)
	if e != nil {
		t.Fatal(e)
	}
	g, e := cipher.NewGCM(b)
	if e != nil {
		t.Fatal(e)
	}
	return &App{cfg: Config{Origin: "https://chat.test", work: dir, sessionKey: k, customHosts: hosts("allowed.example")}, gcm: g, workspace: root}
}
func TestJWTAndCookie(t *testing.T) {
	a := dummy(t)
	c := claim{id(), id(), time.Now().Add(time.Hour).Unix()}
	token := a.token(c)
	if d, ok := a.parse(token); !ok || d != c {
		t.Fatal("valid token rejected")
	}
	if _, ok := a.parse(token + "x"); ok {
		t.Fatal("tampered token accepted")
	}
	c.Expires = 1
	if _, ok := a.parse(a.token(c)); ok {
		t.Fatal("expired token accepted")
	}
	ck := a.cookie(token, 3600)
	if !ck.HttpOnly || !ck.Secure || ck.SameSite != http.SameSiteStrictMode || ck.Path != "/" {
		t.Fatal("insecure cookie")
	}
}
func TestCSRFAndAuth(t *testing.T) {
	a := dummy(t)
	h := a.Handler()
	for _, v := range []struct {
		method, path, origin, mark string
		want                       int
	}{
		{"POST", "/api/auth/register", "", "1", 403},
		{"POST", "/api/auth/register", "https://evil.test", "1", 403},
		{"POST", "/api/auth/register", "https://chat.test", "", 403},
		{"POST", "/api/auth/register", "https://chat.test", "1", 415}, // registration disabled
		{"GET", "/api/chats", "", "", 401},
	} {
		r := httptest.NewRequest(v.method, v.path, nil)
		r.Header.Set("Origin", v.origin)
		r.Header.Set("X-GoLoom", v.mark)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != v.want {
			t.Fatalf("%v: got %d", v, w.Code)
		}
	}
}
func TestSecretsBoundToOwnerAndURL(t *testing.T) {
	a := dummy(t)
	s, e := a.seal("owner", "provider", "https://allowed.example/v1", "secret")
	if e != nil {
		t.Fatal(e)
	}
	if s2, e := a.seal("owner", "provider", "https://allowed.example/v1", "secret"); e != nil || string(s) == string(s2) {
		t.Fatal("ciphertext reused")
	}
	if p, e := a.open("owner", "provider", "https://allowed.example/v1", s); e != nil || p != "secret" {
		t.Fatal("could not decrypt")
	}
	for _, v := range []struct{ u, id, url string }{{"other", "provider", "https://allowed.example/v1"}, {"owner", "other", "https://allowed.example/v1"}, {"owner", "provider", "https://allowed.example/v2"}} {
		if _, e := a.open(v.u, v.id, v.url, s); e == nil {
			t.Fatalf("cross-scope decryption %v", v)
		}
	}
}
func TestEndpointAndPublicAddresses(t *testing.T) {
	a := dummy(t)
	if u, e := a.endpoint("deepseek", "https://unapproved.example/v1"); e != nil || u != defaults["deepseek"] {
		t.Fatal("fixed endpoint changed")
	}
	if u, e := a.endpoint("custom", "https://allowed.example/v1/"); e != nil || u != "https://allowed.example/v1" {
		t.Fatal(u, e)
	}
	for _, u := range []string{"http://allowed.example", "https://allowed.example:443", "https://allowed.example@evil.example", "https://allowed.example/v1?foo=bar", "https://allowed.example/%2e%2e/example", "https://evil.example", "https://127.0.0.1"} {
		if _, e := a.endpoint("custom", u); e == nil {
			t.Fatal("unexpected approved endpoint", u)
		}
	}
	for _, raw := range []string{"127.0.0.1", "169.254.169.254", "10.0.0.1", "100.64.0.1", "192.0.0.1", "224.2.3.4", "::1", "fc00::1", "::ffff:127.0.0.1", "64:ff9b::7f00:1", "2002:7f00::1"} {
		if publicIP(netip.MustParseAddr(raw)) {
			t.Fatal("unsafe IP", raw)
		}
	}
	for _, raw := range []string{"1.1.1.1", "2606:4700:4700::1111"} {
		if !publicIP(netip.MustParseAddr(raw)) {
			t.Fatal("public IP denied", raw)
		}
	}
}
func TestWorkspaceLimitsAndIsolation(t *testing.T) {
	a := dummy(t)
	dir := id() + "/" + id()
	if _, e := a.writeWorkspace(dir, "note.txt", strings.NewReader("hello"), false); e != nil {
		t.Fatal(e)
	}
	if _, e := a.writeWorkspace(dir, "note.txt", strings.NewReader("other"), false); e == nil {
		t.Fatal("overwrite")
	}
	if _, e := a.writeWorkspace(dir, "../escape", strings.NewReader("no"), false); e == nil {
		t.Fatal("accepted traversal")
	}
	if e := a.workspace.Symlink(t.TempDir(), dir+"/escape"); e != nil {
		t.Fatal(e)
	}
	if _, _, e := a.openFile(dir, "escape"); e == nil {
		t.Fatal("followed symlink")
	}
	if _, e := a.writeWorkspace(dir+"/escape", "note.txt", strings.NewReader("oops"), false); e == nil {
		t.Fatal("followed escaped directory symlink")
	}
	if list, e := a.fileEntries(id() + "/" + id()); e != nil || len(list) != 0 {
		t.Fatal("foreign workspace file visible", list, e)
	}
	if _, e := a.writeWorkspace(dir, "large.bin", io.LimitReader(zeroReader{}, maxFile+1), false); e == nil {
		t.Fatal("accepted oversized file")
	}
	list, e := a.fileEntries(dir)
	if e != nil || len(list) != 1 || list[0].Name != "note.txt" || list[0].Size != 5 {
		t.Fatal(list, e)
	}
}

type zeroReader struct{}

func (zeroReader) Read(b []byte) (int, error) { clear(b); return len(b), nil }

func TestAgentWithRealHTTPAndTools(t *testing.T) {
	a := dummy(t)
	u, c := user{ID: id()}, id()
	n := 0
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n++
		if r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer fixture" {
			t.Error("wrong request")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		var req struct {
			Messages []completionMessage `json:"messages"`
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil {
			t.Error("invalid provider request")
		}
		if n == 1 {
			io.WriteString(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call1","type":"function","function":{"name":"file_","arguments":"{\"name\":\"note.txt\","}}]}}]}`+"\n\n")
			io.WriteString(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"name":"write","arguments":"\"content\":\"hello\"}"}}]},"finish_reason":"tool_calls"}]}`+"\n\ndata: [DONE]\n\n")
		} else {
			m := req.Messages[len(req.Messages)-1]
			if m.Role != "tool" || !strings.Contains(m.Content, "note.txt") || m.ToolCallID != "call1" {
				t.Error("tool result missing", m)
			}
			io.WriteString(w, `data: {"choices":[{"delta":{"content":"Saved."},"finish_reason":"stop"}]}`+"\n\ndata: [DONE]\n\n")
		}
	}))
	defer stub.Close()
	a.client = stub.Client()
	rec := httptest.NewRecorder()
	out, e := a.runAgent(context.Background(), streamEvent{rec}, func(context.Context) (string, string, string, string, error) {
		return stub.URL + "/v1", "fixture", "local", "", nil
	}, u, c, []completionMessage{{Role: "user", Content: "make a note"}})
	if e != nil || out != "Saved." || !strings.Contains(rec.Body.String(), "event: status") || !strings.Contains(rec.Body.String(), "event: delta") {
		t.Fatal(out, e, rec.Body.String())
	}
	if list, e := a.fileEntries(u.ID + "/" + c); e != nil || len(list) != 1 || list[0].Size != 5 {
		t.Fatal(list, e)
	}
}
func TestRejectTruncatedStreamAndInvalidToolIndex(t *testing.T) {
	for _, body := range []string{
		`data: {"choices":[{"delta":{"content":"Partial"}}]}` + "\n",
		`data: {"choices":[{"delta":{"tool_calls":[{"index":8,"id":"bad","type":"function","function":{"name":"file_read","arguments":"{}"}}]}}]}` + "\ndata: [DONE]\n",
	} {
		if _, e := readCompletion(strings.NewReader(body), func(string) error { return nil }); e == nil {
			t.Fatal("malformed stream accepted")
		}
	}
}

func TestAuthThrottle(t *testing.T) {
	var l authLimiter
	n := time.Now()
	if !l.allow(n, "fixture", 2, time.Minute) || !l.allow(n, "fixture", 2, time.Minute) || l.allow(n, "fixture", 2, time.Minute) {
		t.Fatal("incorrect auth rate limit")
	}
	if !l.allow(n.Add(time.Minute), "fixture", 2, time.Minute) {
		t.Fatal("auth limit did not expire")
	}
}

func TestWebFetchApprovalAndExtraction(t *testing.T) {
	a := dummy(t)
	a.cfg.webHosts = hosts("docs.example")
	if _, e := a.webTarget("https://docs.example/page"); e != nil {
		t.Fatal(e)
	}
	for _, raw := range []string{"http://docs.example/", "https://unapproved.example/", "https://docs.example:443", "https://docs.example@evil.example/", "https://docs.example/page#fragment"} {
		if _, e := a.webTarget(raw); e == nil {
			t.Fatal(raw)
		}
	}
	cooked := extractPage([]byte(`<!doctype html><head><title>Noise</title></head><body><h2>Title</h2><p>Visible &amp; text</p><script>do not extract</script><img src="https://unused.example/images.gif"></body>`))
	if !strings.Contains(cooked, "## Title") || !strings.Contains(cooked, "Visible & text") || strings.Contains(cooked, "do not extract") || strings.Contains(cooked, "Noise") || strings.Contains(cooked, "unused.example") {
		t.Fatal(cooked)
	}
}

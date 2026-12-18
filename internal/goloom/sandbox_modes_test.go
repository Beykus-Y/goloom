package goloom

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/Beykus-Y/goloom/internal/sandbox"
)

func artifactFixture(raw []byte) sandboxArtifact {
	return sandboxArtifact{sandboxArtifactInfo{"rules", "rules.bin", fmt.Sprintf("%x", sha256.Sum256(raw))}, "https://assets.example.org/v1/rules.bin"}
}

type artifactTransport func(*http.Request) (*http.Response, error)

func (f artifactTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestSandboxArtifactCatalogIsClosed(t *testing.T) {
	art := artifactFixture([]byte("x"))
	parse := func(items []sandboxArtifact) error {
		v, _ := json.Marshal(items)
		_, e := parseSandboxArtifacts(string(v))
		return e
	}
	if e := parse([]sandboxArtifact{art}); e != nil {
		t.Fatal(e)
	}
	if e := parse([]sandboxArtifact{art, art}); e == nil {
		t.Fatal("duplicate id/name")
	}
	for _, bad := range []string{"http://assets.example.org/x", "https://assets.example.org:444/x", "https://127.0.0.1/x", "https://[::1]/x", "https://dns.localhost/x", "https://user:token@assets.example.org/x", "https://assets.example.org/x?token=secret", "https://assets.example.org/x#sub", "https://*.example.org/x"} {
		changed := art
		changed.URL = bad
		if parse([]sandboxArtifact{changed}) == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	changed := art
	changed.Filename = "../outside"
	if parse([]sandboxArtifact{changed}) == nil {
		t.Fatal("unsafe name")
	}
	changed = art
	changed.SHA256 = "auto"
	if parse([]sandboxArtifact{changed}) == nil {
		t.Fatal("unverified catalog")
	}
	p := sandboxPreferences{Approval: "confirm", Network: "artifacts", Artifacts: []string{"rules"}}
	for _, tc := range []struct {
		name   string
		status int
		data   []byte
		want   bool
	}{{"valid", 200, []byte("x"), true}, {"wrong_digest", 200, []byte("y"), false}, {"over_size", 200, bytes.Repeat([]byte{1}, artifactMax+1), false}, {"redirect", 302, nil, false}} {
		t.Run(tc.name, func(t *testing.T) {
			count := 0
			transport := artifactTransport(func(r *http.Request) (*http.Response, error) {
				count++
				if r.URL.String() != art.URL || r.Method != "GET" || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" || r.Body != nil {
					t.Fatalf("unexpected fetch %v", r.URL)
				}
				h := make(http.Header)
				if tc.status == 302 {
					h.Set("Location", "http://localhost/private")
				}
				return &http.Response{StatusCode: tc.status, Header: h, ContentLength: -1, Body: io.NopCloser(bytes.NewReader(tc.data))}, nil
			})
			client := newPublicClient()
			client.Transport = transport
			a := App{cfg: Config{sandboxArtifacts: map[string]sandboxArtifact{"rules": art}}, client: client, sandbox: &http.Client{}}
			out, e := a.sandboxDependencies(context.Background(), p)
			if (e == nil) != tc.want || count != 1 {
				t.Fatalf("unexpected result %+v %v count=%d", out, e, count)
			}
			if e == nil && (len(out) != 1 || out[0].Name != "goloom-deps/rules.bin" || string(out[0].Data) != "x") {
				t.Fatal(out)
			}
			bad := p
			bad.Artifacts = []string{"https://attacker.example/file"}
			if _, e = a.sandboxDependencies(context.Background(), bad); e == nil || count != 1 {
				t.Fatal("fetched outside catalog")
			}
			if f, e := a.sandboxDependencies(context.Background(), sandboxPreferences{Approval: "auto", Network: "offline"}); e != nil || len(f) != 0 || count != 1 {
				t.Fatal("offline made a request")
			}
		})
	}
}

// Only run the fixed benign fixture command, never execute a model-provided
// shell on the test host. The real Docker profile is checked independently.
type pinnedArtifactRunner struct {
	py, dir string
	calls   int
}

const depsBash = "wc -c < goloom-deps/rules.bin"

func (f *pinnedArtifactRunner) Run(ctx context.Context, in sandbox.Input) (sandbox.Result, error) {
	if in.Tool != "bash_exec" || in.Source != depsBash || len(in.Sources) != 1 || in.Sources[0].Name != "goloom-deps/rules.bin" {
		return sandbox.Result{}, fmt.Errorf("unexpected sandbox input")
	}
	f.calls++
	raw, _ := json.Marshal(in)
	cmd := exec.CommandContext(ctx, f.py, "-I", "-B", "-c", `import runpy,sys,pathlib,tempfile
with tempfile.TemporaryDirectory(dir=sys.argv[2]) as d:
 fn=runpy.run_path(sys.argv[1])["main"];fn.__globals__["WORK"]=pathlib.Path(d);fn()`, "../../sandbox/goloom_worker.py", f.dir)
	cmd.Stdin = bytes.NewReader(raw)
	data, e := cmd.Output()
	if e != nil {
		return sandbox.Result{}, e
	}
	var out sandbox.Result
	e = json.Unmarshal(data, &out)
	return out, e
}
func TestPostgresPerChatSandboxModesAndPinnedDownload(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux worker")
	}
	py, e := exec.LookPath("python3")
	if e != nil {
		t.Skip("Python worker not installed")
	}
	ctx, db, cfg := accessFixture(t)
	a, e := New(ctx, cfg, db)
	if e != nil {
		t.Fatal(e)
	}
	defer a.Close()
	runner := &pinnedArtifactRunner{py: py, dir: t.TempDir()}
	token := strings.Repeat("a", 36)
	broker, e := sandbox.New(cfg.work, token, runner)
	if e != nil {
		t.Fatal(e)
	}
	defer broker.Close()
	b := httptest.NewServer(broker)
	defer b.Close()
	a.sandbox = &http.Client{Transport: fixtureTransport{b.URL, b.Client()}}
	a.cfg.sandboxToken = token
	h := a.Handler()
	reg := apiAccess(t, h, "POST", "/api/auth/register", loginBody("chat-policy@example.test", ""), nil, 201)
	owner := reg.Result().Cookies()[0]
	u := parseAccess[user](t, reg)
	claims, _ := a.parse(owner.Value)
	u.sessionID = claims.ID
	member := apiAccess(t, h, "POST", "/api/auth/register", loginBody("other-policy@example.test", ""), nil, 201).Result().Cookies()[0]
	ch := parseAccess[chat](t, apiAccess(t, h, "POST", "/api/chats", `{"title":"Build"}`, owner, 201))
	another := parseAccess[chat](t, apiAccess(t, h, "POST", "/api/chats", `{"title":"Default"}`, owner, 201))
	urlFor := func(id string) string { return "/api/chats/" + id + "/sandbox/preferences" }
	path := urlFor(ch.ID)
	get := func(path string) sandboxView {
		return parseAccess[sandboxView](t, apiAccess(t, h, "GET", path, "", owner, 200))
	}
	v := get(path)
	if v.Approval != "confirm" || v.Network != "offline" || v.NetworkAvailable {
		t.Fatal(v)
	}
	body := `{"approval":"auto","network":"artifacts","artifacts":["rules"]}`
	apiAccess(t, h, "PUT", path, body, nil, 401)
	apiAccess(t, h, "PUT", path, body, member, 404)
	apiAccess(t, h, "PUT", path, body, owner, 400)
	data := bytes.Repeat([]byte{0, 255, 42}, 131072)
	art := artifactFixture(data)
	a.cfg.sandboxArtifacts = map[string]sandboxArtifact{art.ID: art}
	a.client = &http.Client{Transport: artifactTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != art.URL || r.Header.Get("Authorization") != "" {
			return nil, fmt.Errorf("unexpected HTTP call")
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(data))}, nil
	})}
	apiAccess(t, h, "PUT", path, `{"approval":"auto","network":"artifacts","artifacts":["unknown"]}`, owner, 400)
	saved := apiAccess(t, h, "PUT", path, body, owner, 200)
	if strings.Contains(saved.Body.String(), "https://") || !get(path).NetworkAvailable || get(urlFor(another.ID)).Approval != "confirm" {
		t.Fatal("preferences leaked")
	}
	if e = a.migrate(ctx); e != nil {
		t.Fatal(e)
	}
	approve := false
	revoke := false
	stream := streamEvent{mu: &sync.Mutex{}, record: func(name string, v json.RawMessage) error {
		if name == "sandbox_approval" {
			t.Fatal("auto mode asked for another approval")
		}
		if name == "sandbox_auto" {
			var ev struct {
				Source, Network string
				Artifacts       []string
			}
			if json.Unmarshal(v, &ev) != nil || ev.Source != depsBash || ev.Network != "artifacts" || len(ev.Artifacts) != 1 {
				t.Fatal("missing audit details")
			}
			approve = true
			if revoke {
				apiAccess(t, h, "PUT", path, `{"approval":"confirm","network":"offline","artifacts":[]}`, owner, 200)
			}
		}
		return nil
	}}
	call, ok := pulseSandboxCall(pulseFixtureCall("sandbox_exec", `{"language":"bash","cmd":"wc -c < goloom-deps/rules.bin"}`))
	if !ok {
		t.Fatal("test bug")
	}
	run := func() string { answer, _ := a.sandboxTool(ctx, stream, u, ch.ID, call); return answer }
	got := run()
	var event sandboxEvent
	if !approve || json.Unmarshal([]byte(got), &event) != nil || event.State != "completed" || strings.TrimSpace(event.Stdout) != fmt.Sprint(len(data)) || len(event.Files) != 0 || runner.calls != 1 {
		t.Fatalf("fixture run: %s runner=%d", got, runner.calls)
	}
	// Pinned bytes must not leak into persistent workspace outputs.
	if files, e := a.fileEntries(filepath.Join(u.ID, ch.ID)); e != nil || len(files) != 0 {
		t.Fatal(files, e)
	}
	// Manifest changes require re-selection. Neither older opt-in nor a stale
	// queued auto event is enough to authorize a different snapshot.
	old := art
	old.SHA256 = strings.Repeat("f", 64)
	a.cfg.sandboxArtifacts[art.ID] = old
	if !get(path).NeedsReselection || !strings.Contains(run(), "reselect") || runner.calls != 1 {
		t.Fatal("catalog mutation accepted")
	}
	a.cfg.sandboxArtifacts[art.ID] = art
	revoke = true
	got = run()
	if !strings.Contains(got, "preferences changed") || runner.calls != 1 {
		t.Fatal(got)
	}
}

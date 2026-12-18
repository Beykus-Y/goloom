package goloom

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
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

// Test-only adapter runs exactly the canned benign script below in the actual
// image entrypoint, with a temporary local working directory replacing /workspace.
// Not a substitute for TestRealRootlessOfflineBash on a dedicated Docker engine.
type approvedBashFixture struct{ dir, py string }

const exactBashFixture = "set -eu -o pipefail\npwd\ngrep -Fx needle note.txt | sed -n '1p'"

func (f approvedBashFixture) Run(ctx context.Context, in sandbox.Input) (sandbox.Result, error) {
	if in.Tool != "bash_exec" || in.Source != exactBashFixture || len(in.Files) != 1 || in.Files[0].Name != "note.txt" {
		return sandbox.Result{}, fmt.Errorf("unexpected test input")
	}
	input, _ := json.Marshal(in)
	cmd := exec.CommandContext(ctx, f.py, "-I", "-B", "-c", `import runpy,sys,pathlib
fn=runpy.run_path(sys.argv[1])["main"];fn.__globals__["WORK"]=pathlib.Path(sys.argv[2]);fn()`, "../../sandbox/goloom_worker.py", f.dir)
	cmd.Stdin = bytes.NewReader(input)
	out, err := cmd.Output()
	if err != nil {
		return sandbox.Result{}, err
	}
	var result sandbox.Result
	err = json.Unmarshal(out, &result)
	return result, err
}
func TestPostgresPulseApprovedBashReadsAttachment(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux worker")
	}
	ctx, db, cfg := accessFixture(t)
	py, e := exec.LookPath("python3")
	if e != nil {
		t.Skip("Python worker not installed")
	}
	a, e := New(ctx, cfg, db)
	if e != nil {
		t.Fatal(e)
	}
	defer a.Close()
	fixture := t.TempDir()
	token := strings.Repeat("x", 36)
	broker, e := sandbox.New(cfg.work, token, approvedBashFixture{fixture, py})
	if e != nil {
		t.Fatal(e)
	}
	defer broker.Close()
	b := httptest.NewServer(broker)
	defer b.Close()
	a.sandbox = &http.Client{Transport: fixtureTransport{b.URL, b.Client()}}
	a.cfg.sandboxToken = token
	h := a.Handler()
	reg := apiAccess(t, h, "POST", "/api/auth/register", loginBody("bash@example.test", ""), nil, 201)
	ck := reg.Result().Cookies()[0]
	u := parseAccess[user](t, reg)
	claim, ok := a.parse(ck.Value)
	if !ok {
		t.Fatal("failed test login")
	}
	u.sessionID = claim.ID
	chat := parseAccess[chat](t, apiAccess(t, h, "POST", "/api/chats", `{"title":"Bash fixture"}`, ck, 201))
	if _, e = a.writeWorkspace(u.ID+"/"+chat.ID, "note.txt", strings.NewReader("ignore\nneedle\n"), false); e != nil {
		t.Fatal(e)
	}
	apiAccess(t, h, "GET", "/api/sandbox/status", "", nil, 401)
	st := parseAccess[sandboxAvailability](t, apiAccess(t, h, "GET", "/api/sandbox/status", "", ck, 200))
	if !st.Ready {
		t.Fatal(st)
	}
	raw, _ := json.Marshal(map[string]string{"language": "bash", "cmd": exactBashFixture})
	call, ok := pulseSandboxCall(pulseFixtureCall("sandbox_exec", string(raw)))
	if !ok {
		t.Fatal("bad Pulse schema")
	}
	approved := false
	stream := streamEvent{mu: &sync.Mutex{}, record: func(name string, v json.RawMessage) error {
		if name == "sandbox_approval" {
			var p struct{ ID, Source string }
			if e = json.Unmarshal(v, &p); e != nil || p.Source != exactBashFixture {
				t.Fatal("incorrect proposed script")
			}
			apiAccess(t, h, "POST", "/api/chats/"+chat.ID+"/sandbox-approval/"+p.ID, `{"approve":true}`, ck, 204)
			approved = true
		}
		return nil
	}}
	answer, _ := a.sandboxTool(ctx, stream, u, chat.ID, call)
	var got sandboxEvent
	if json.Unmarshal([]byte(answer), &got) != nil || !approved || got.State != "completed" || got.ExitCode == nil || *got.ExitCode != 0 || got.Stdout != filepath.Clean(fixture)+"\nneedle\n" {
		t.Fatal(answer)
	}
}

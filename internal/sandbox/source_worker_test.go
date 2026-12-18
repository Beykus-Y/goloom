package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// Run the actual Python image entrypoint, but in a temporary local fixture.
// This is not a Docker isolation or deployed-image test.
func TestWorkerSelectedSourcesInDisposableTree(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux worker")
	}
	py, e := exec.LookPath("python3")
	if e != nil {
		t.Skip("no python3")
	}
	code := `import runpy,sys,pathlib
mod=runpy.run_path(sys.argv[1]);fn=mod["main"];fn.__globals__["WORK"]=pathlib.Path(sys.argv[2]);fn()`
	fixture := t.TempDir()
	body, _ := json.Marshal(Input{Tool: "bash_exec", Source: "cat src/pkg/file.go; printf changed > src/pkg/file.go; printf yes > result.txt", Sources: []File{{"src/pkg/file.go", []byte("visible")}}})
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, py, "-I", "-B", "-c", code, "../../sandbox/goloom_worker.py", fixture)
	cmd.Stdin = bytes.NewReader(body)
	raw, e := cmd.CombinedOutput()
	if e != nil {
		t.Fatalf("worker: %v: %s", e, raw)
	}
	var got Result
	if json.Unmarshal(raw, &got) != nil || got.ExitCode != 0 || got.Stdout != "visible" || got.SourcesLoaded != 1 || len(got.Files) != 1 || got.Files[0].Name != "result.txt" || string(got.Files[0].Data) != "yes" {
		t.Fatalf("unexpected worker result: %s", raw)
	}
}

func TestOldWorkerCannotSilentlyDropSources(t *testing.T) {
	u, c := strings.Repeat("a", 32), strings.Repeat("b", 32)
	dir := t.TempDir()
	if e := os.MkdirAll(filepath.Join(dir, u, c), 0700); e != nil {
		t.Fatal(e)
	}
	token := strings.Repeat("x", 36)
	b, e := New(dir, token, fakeRun(func(_ context.Context, i Input) (Result, error) {
		if len(i.Sources) != 1 {
			t.Fatal(i)
		}
		return Result{Files: []File{{"wrong.txt", []byte("drop")}}}, nil
	}))
	if e != nil {
		t.Fatal(e)
	}
	defer b.Close()
	body, _ := json.Marshal(Request{User: u, Chat: c, Tool: "bash_exec", Source: "true", Sources: []File{{"src/a", []byte("source")}}})
	r := httptest.NewRequest("POST", "/run", bytes.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	b.ServeHTTP(w, r)
	if w.Code != 409 {
		t.Fatal(w.Code)
	}
	if _, e := os.Stat(filepath.Join(dir, u, c, "wrong.txt")); !os.IsNotExist(e) {
		t.Fatal("unacknowledged writes published")
	}
}

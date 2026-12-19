package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type fakeRun func(context.Context, Input) (Result, error)

func (f fakeRun) Run(c context.Context, i Input) (Result, error) { return f(c, i) }

func TestBrokerScopedPublication(t *testing.T) {
	root := t.TempDir()
	u, c := strings.Repeat("a", 32), strings.Repeat("b", 32)
	path := filepath.Join(root, u, c)
	if e := os.MkdirAll(path, 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(filepath.Join(path, "before.txt"), []byte("old"), 0600); e != nil {
		t.Fatal(e)
	}
	token := strings.Repeat("t", 36)
	hits := 0
	b, e := New(root, token, fakeRun(func(_ context.Context, i Input) (Result, error) {
		hits++
		if i.Tool != "python_exec" || len(i.Files) != 1 || string(i.Files[0].Data) != "old" {
			t.Fatalf("unexpected input %#v", i)
		}
		return Result{Stdout: "ok", Files: []File{{"after.txt", []byte("new")}}}, nil
	}))
	if e != nil {
		t.Fatal(e)
	}
	defer b.Close()
	payload, _ := json.Marshal(Request{User: u, Chat: c, Tool: "python_exec", Source: "print('hello')"})
	call := func(bearer string) int {
		r := httptest.NewRequest("POST", "/run", bytes.NewReader(payload))
		r.Header.Set("Authorization", bearer)
		w := httptest.NewRecorder()
		b.ServeHTTP(w, r)
		return w.Code
	}
	if status := call("Bearer wrong"); status != 401 || hits != 0 {
		t.Fatal(status, hits)
	}
	if status := call("Bearer " + token); status != 200 || hits != 1 {
		t.Fatal(status, hits)
	}
	if v, e := os.ReadFile(filepath.Join(path, "after.txt")); e != nil || string(v) != "new" {
		t.Fatal(string(v), e)
	}
	if v, e := os.ReadFile(filepath.Join(path, "before.txt")); e != nil || string(v) != "old" {
		t.Fatal("deletions propagated", e)
	}
}
func TestBrokerRejectsLinkedChat(t *testing.T) {
	dir := t.TempDir()
	u, c := strings.Repeat("a", 32), strings.Repeat("b", 32)
	other := filepath.Join(dir, "other")
	if e := os.Mkdir(other, 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.Mkdir(filepath.Join(dir, u), 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.Symlink(other, filepath.Join(dir, u, c)); e != nil {
		t.Skip(e)
	}
	token := strings.Repeat("t", 36)
	b, e := New(dir, token, fakeRun(func(context.Context, Input) (Result, error) {
		t.Fatal("linked chat reached runner")
		return Result{}, nil
	}))
	if e != nil {
		t.Fatal(e)
	}
	defer b.Close()
	bts, _ := json.Marshal(Request{User: u, Chat: c, Tool: "bash_exec", Source: "echo ok"})
	r := httptest.NewRequest("POST", "/run", bytes.NewReader(bts))
	r.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	b.ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatal(w.Code)
	}
}
func TestDockerInvocationOfflineAndUnprivileged(t *testing.T) {
	args := strings.Join(runArgs("fixture", "sha256:"+strings.Repeat("0", 64)), " ")
	for _, must := range []string{"--network=none", "--read-only", "--cap-drop=ALL", "--pids-limit=64", "--user=10001:10001", "--pull=never", "--tmpfs=/workspace", "--log-driver=none"} {
		if !strings.Contains(args, must) {
			t.Fatal(must)
		}
	}
	for _, mustNot := range []string{"--mount", "--volume", "--privileged", "host.docker.internal", "docker.sock"} {
		if strings.Contains(args, mustNot) {
			t.Fatal(mustNot)
		}
	}
}

func TestSourceSelectionNeverPublishesNestedOutput(t *testing.T) {
	b := func(s string) File { return File{s, []byte("selected source")} }
	if !validSourceSelection([]File{b("README.md")}, []File{b("src/dir/main.go")}) {
		t.Fatal("valid selection rejected")
	}
	for _, sources := range [][]File{{b("src/a"), b("src/a")}, {b("src/a"), b("src/a/b")}, {b("README.md/a")}, {b("other/../outside")}, {b("nested/.git/token")}, {b("other/private\\path")}} {
		if validSourceSelection([]File{b("README.md")}, sources) {
			t.Fatal("invalid source selection accepted")
		}
	}
	dir := t.TempDir()
	root, e := os.OpenRoot(dir)
	if e != nil {
		t.Fatal(e)
	}
	defer root.Close()
	if e = publish(root, nil, []File{b("src/main.go")}); e == nil {
		t.Fatal("published nested sandbox output")
	}
}

package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// Run the actual image entrypoint and native Git binary on a local fixture.
// No Docker, GitHub token, network or remote repository is involved.
func TestWorkerNativeGitOnExactOfflineInputs(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux worker")
	}
	py, e := exec.LookPath("python3")
	if e != nil {
		t.Skip("no python3")
	}
	if _, e = os.Stat("/usr/bin/git"); e != nil {
		t.Skip("no git")
	}
	init, e := filepath.Abs("../../sandbox/goloom-git-init")
	if e != nil {
		t.Fatal(e)
	}
	if strings.Contains(init, "'") {
		t.Fatal("unexpected test repo path")
	}
	code := "set -eu\npython3 -I '" + init + "' >/dev/null\n" + `test "$(git branch --show-current)" = work
test -z "$(git remote)"
test -z "$(git status --porcelain)"
test "$(git config --get core.hooksPath)" = /dev/null
test -z "$(git config --get credential.helper)"
test -z "${GITHUB_TOKEN-}"
grep -q alpha src/file.go
sed -i s/alpha/beta/ src/file.go
git diff -- src/file.go | grep -q '^+beta$'
git add -- src/file.go && git commit -qm checked && git status --porcelain
git show HEAD:src/file.go > result.txt
git log -1 --format=%s`
	body, _ := json.Marshal(Input{Tool: "bash_exec", Source: code, Sources: []File{{"src/file.go", []byte("alpha\n")}}})
	dir := t.TempDir()
	cmdCtx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cmdCtx, py, "-I", "-B", "-c", `import runpy,sys,pathlib
fn=runpy.run_path(sys.argv[1])["main"];fn.__globals__["WORK"]=pathlib.Path(sys.argv[2]);fn()`, "../../sandbox/goloom_worker.py", dir)
	cmd.Stdin = bytes.NewReader(body)
	raw, e := cmd.CombinedOutput()
	if e != nil {
		t.Fatalf("worker: %v: %s", e, raw)
	}
	var got Result
	if json.Unmarshal(raw, &got) != nil || got.ExitCode != 0 || got.Stdout != "checked\n" || got.SourcesLoaded != 1 || len(got.Files) != 1 || got.Files[0].Name != "result.txt" || string(got.Files[0].Data) != "beta\n" {
		t.Fatalf("unexpected worker result: %s", raw)
	}
}

func TestSandboxFitsPublicRepoTopLevelSnapshot(t *testing.T) {
	dir := t.TempDir()
	for i := 0; i < 48; i++ {
		name := strings.Repeat("x", i+1)
		if e := os.WriteFile(filepath.Join(dir, name), []byte("bounded test\n"), 0600); e != nil {
			t.Fatal(e)
		}
	}
	root, e := os.OpenRoot(dir)
	if e != nil {
		t.Fatal(e)
	}
	defer root.Close()
	files, e := readInputs(root)
	if e != nil || len(files) != 48 {
		t.Fatalf("imported public snapshot should fit sandbox: %d / %v", len(files), e)
	}
}

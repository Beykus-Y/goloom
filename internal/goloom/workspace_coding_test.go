package goloom

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
)

func TestExactUnifiedPatch(t *testing.T) {
	header := "--- a/code.go\n+++ b/code.go\n"
	cases := []struct{ name, old, diff, want string }{
		{"two separated hunks", "a\nb\nc\nd\n", "@@ -1,2 +1,3 @@\n a\n-b\n+B\n+BB\n@@ -4 +5 @@\n-d\n+D\n", "a\nB\nBB\nc\nD\n"},
		{"EOF no LF", "a\nb", "@@ -2 +2 @@\n-b\n\\ No newline at end of file\n+B\n\\ No newline at end of file\n", "a\nB"},
		{"add to empty existing", "", "@@ -0,0 +1 @@\n+hello\n", "hello\n"},
		{"remove final line", "a\nb\n", "@@ -2 +1,0 @@\n-b\n", "a\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b, e := exactUnifiedPatch("code.go", []byte(c.old), header+c.diff)
			if e != nil || string(b) != c.want {
				t.Fatalf("%q %v", b, e)
			}
		})
	}
	diff := "@@ -1 +1 @@\n-a\n+A\n"
	for _, p := range []string{
		"--- a/else\n+++ b/code.go\n" + diff, header + "@@ -2 +2 @@\n-a\n+A\n", header + "@@ -1 +2 @@\n-a\n+A\n", header + diff + header + diff,
		header + "@@ -1 +1 @@\n-Z\n+A\n", header + "@@ -1,3 +1 @@\n-a\n+A\n", header + diff + "@@ -1 +1 @@\n-a\n+A\n",
		header + "@@ -0,0 +1 @@\n+blind\n", header + "@@ -1 +1 @@\n-a\n+A\n\\ No newline at end of file\n",
		"diff --git a/code.go b/code.go\nold mode 100644\nnew mode 100755\n" + header + diff,
		header + "@@ -1 +1 @@\n-a\n+x\x00\n",
	} {
		if b, e := exactUnifiedPatch("code.go", []byte("a\nb\n"), p); e == nil {
			t.Fatalf("invalid patch accepted %q => %q", p, b)
		}
	}
}
func TestCodingToolsWorkspaceBoundaries(t *testing.T) {
	a := dummy(t)
	ctx := context.Background()
	u := user{ID: id()}
	chat := id()
	dir := u.ID + "/" + chat
	run := func(name string, p map[string]string) (string, []fileEntry) {
		raw, _ := json.Marshal(p)
		return a.pulseWorkspaceTool(ctx, u, chat, pulseFixtureCall(name, string(raw)))
	}
	write := func(n, s string) {
		t.Helper()
		if _, e := a.writeWorkspace(dir, n, strings.NewReader(s), false); e != nil {
			t.Fatal(e)
		}
	}
	write("demo.txt", "old\nsee .* here\n")
	write("credentials.json", "secret .*")
	write("binary.bin", "bin\x00.*")
	if e := a.workspace.Symlink("demo.txt", dir+"/link.txt"); e != nil {
		t.Fatal(e)
	}
	r, _ := run("file_search", map[string]string{"query": ".*"})
	if !strings.Contains(r, "see .* here") || strings.Contains(r, "secret") || strings.Contains(r, "link.txt") || strings.Contains(r, "binary.bin") {
		t.Fatal(r)
	}
	head := "--- a/demo.txt\n+++ b/demo.txt\n"
	valid := head + "@@ -1 +1 @@\n-old\n+new\n"
	r, files := run("apply_diff", map[string]string{"path": "demo.txt", "patch": valid + "@@ -2 +2 @@\n-not found\n+oops\n"})
	if !strings.HasPrefix(r, "Error:") || len(files) != 0 {
		t.Fatal(r, files)
	}
	read := func() string {
		f, e := a.workspace.ReadFile(dir + "/demo.txt")
		if e != nil {
			t.Fatal(e)
		}
		return string(f)
	}
	if read() != "old\nsee .* here\n" {
		t.Fatal("partial patch")
	}
	r, files = run("apply_diff", map[string]string{"path": "demo.txt", "patch": valid})
	if strings.HasPrefix(r, "Error:") || len(files) != 1 || read() != "new\nsee .* here\n" {
		t.Fatal(r, files)
	}
	r, _ = run("apply_diff", map[string]string{"path": "demo.txt", "patch": valid})
	if !strings.Contains(r, "conflict") {
		t.Fatal(r)
	}
	for _, k := range []string{"../demo.txt", "/dir/demo.txt", "src/.git/config", "keys/private.key", "passwords.txt", "credentials.json", "link.txt"} {
		for _, tool := range []string{"apply_diff", "file_search"} {
			args := map[string]string{"path": k}
			if tool == "apply_diff" {
				args["patch"] = strings.ReplaceAll(valid, "demo.txt", k)
			} else {
				args["query"] = "secret"
			}
			r, _ = run(tool, args)
			if !strings.HasPrefix(r, "Error:") {
				t.Fatalf("%s %s: %s", tool, k, r)
			}
		}
	}
	other, _ := a.pulseWorkspaceTool(ctx, user{ID: id()}, chat, pulseFixtureCall("file_search", `{"query":"new","path":"demo.txt"}`))
	if !strings.HasPrefix(other, "Error:") {
		t.Fatal("cross-account read:", other)
	}
	if _, e := a.workspace.Stat(dir + "/link.txt"); os.IsNotExist(e) {
		t.Fatal(e)
	}
}
func TestCodingSearchBoundAndSandboxLanguage(t *testing.T) {
	a := dummy(t)
	u := user{ID: id()}
	chat := id()
	if _, e := a.writeWorkspace(u.ID+"/"+chat, "long.txt", strings.NewReader(strings.Repeat(strings.Repeat("<", 160)+"\n", 100)), false); e != nil {
		t.Fatal(e)
	}
	got, _ := a.pulseWorkspaceTool(context.Background(), u, chat, pulseFixtureCall("file_search", `{"query":"<<<"}`))
	var result codingSearchPage
	if len(got) > pulseToolBudget || json.Unmarshal([]byte(got), &result) != nil || !result.Truncated || len(result.Hits) == 0 {
		t.Fatal(got)
	}
	listed := func() bool {
		for _, t := range a.pulseWorkspaceSpecs() {
			if t.Function.Name == "sandbox_exec" {
				return true
			}
		}
		return false
	}
	if listed() {
		t.Fatal("advertised absent broker")
	}
	a.sandbox = &http.Client{}
	if !listed() {
		t.Fatal("missing sandbox tool")
	}
	for _, s := range []struct{ args, name string }{
		{`{"cmd":"print(2+2)","language":"python"}`, "python_exec"}, {`{"cmd":"grep -n hi a.txt | sed -n '1p'"}`, "bash_exec"}, {`{"cmd":"id","language":"host"}`, ""}, {`{"cmd":"true","autoApprove":true}`, ""},
	} {
		v, ok := pulseSandboxCall(pulseFixtureCall("sandbox_exec", s.args))
		if ok != (s.name != "") || ok && v.Function.Name != s.name {
			t.Fatal(s, v, ok)
		}
	}
}

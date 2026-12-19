package goloom

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Beykus-Y/goloom/internal/sandbox"
)

// Only the fixed fixture below is executed locally; no user/model code or
// network goes to the test process. Production uses the offline Docker runner.
type cloneFixtureRunner struct{ dir, python string }

const cloneFixtureBash = "set -eu\ncd repo\nfind . -name fixture.txt\ngrep -nF verified nested/deeper/fixture.txt\ntest -z \"${GH_TOKEN:-}\""

func (f cloneFixtureRunner) Run(ctx context.Context, in sandbox.Input) (sandbox.Result, error) {
	if in.Tool != "bash_exec" || in.Source != cloneFixtureBash || in.Clone == nil || in.Clone.Files != 1 || len(in.Sources) != 0 {
		return sandbox.Result{}, fmt.Errorf("unexpected test input")
	}
	input, e := json.Marshal(in)
	if e != nil {
		return sandbox.Result{}, e
	}
	cmd := exec.CommandContext(ctx, f.python, "-I", "-B", "-c", `import runpy,sys,pathlib
fn=runpy.run_path(sys.argv[1])["main"];fn.__globals__["WORK"]=pathlib.Path(sys.argv[2]);fn()`, "../../sandbox/goloom_worker.py", f.dir)
	cmd.Stdin = bytes.NewReader(input)
	out, e := cmd.CombinedOutput()
	if e != nil {
		return sandbox.Result{}, fmt.Errorf("Bash fixture: %w: %s", e, out)
	}
	var result sandbox.Result
	e = json.Unmarshal(out, &result)
	return result, e
}

func TestPostgresCheckoutReachesBashWithoutSparseFileReads(t *testing.T) {
	ctx, db, cfg := accessFixture(t)
	python, e := exec.LookPath("python3")
	if e != nil {
		t.Skip("requires Python worker")
	}
	a, e := New(ctx, cfg, db)
	if e != nil {
		t.Fatal(e)
	}
	defer a.Close()
	const repo = "example/source"
	const ref = "main"
	branch := strings.Repeat("a", 40)
	tree := strings.Repeat("b", 40)
	file := []byte("this deep source was verified\n")
	rel := "nested/deeper/fixture.txt"
	var zipRaw bytes.Buffer
	writer := zip.NewWriter(&zipRaw)
	entry, e := writer.Create("source-root/" + rel)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = entry.Write(file); e != nil {
		t.Fatal(e)
	}
	if e = writer.Close(); e != nil {
		t.Fatal(e)
	}
	a.client = &http.Client{Transport: artifactTransport(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("Authorization") != "" {
			t.Error("public fetch sent authorization")
		}
		value := any(nil)
		status := 200
		header := make(http.Header)
		switch r.URL.Host + r.URL.Path {
		case "api.github.com/repos/" + repo:
			value = map[string]any{"full_name": repo, "private": false}
		case "api.github.com/repos/" + repo + "/git/ref/heads/" + ref:
			value = map[string]any{"object": map[string]string{"sha": branch, "type": "commit"}}
		case "api.github.com/repos/" + repo + "/git/commits/" + branch:
			value = map[string]any{"sha": branch, "tree": map[string]string{"sha": tree}}
		case "api.github.com/repos/" + repo + "/git/trees/" + tree:
			value = map[string]any{"sha": tree, "tree": []gitEntry{{Path: rel, Mode: "100644", Type: "blob", SHA: blobID(file), Size: len(file)}}}
		case "api.github.com/repos/" + repo + "/zipball/" + branch:
			status = 302
			header.Set("Location", "https://codeload.github.com/"+repo+"/legacy.zip/"+branch)
		case "codeload.github.com/" + repo + "/legacy.zip/" + branch:
			return &http.Response{StatusCode: 200, Header: header, Body: io.NopCloser(bytes.NewReader(zipRaw.Bytes()))}, nil
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			status = 404
		}
		b, _ := json.Marshal(value)
		return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(bytes.NewReader(b))}, nil
	})}
	token := strings.Repeat("q", 36)
	b, e := sandbox.New(cfg.work, token, cloneFixtureRunner{t.TempDir(), python})
	if e != nil {
		t.Fatal(e)
	}
	defer b.Close()
	hs := httptest.NewServer(b)
	defer hs.Close()
	a.sandbox = &http.Client{Transport: fixtureTransport{hs.URL, hs.Client()}}
	a.cfg.sandboxToken = token

	h := a.Handler()
	reg := apiAccess(t, h, "POST", "/api/auth/register", loginBody("clone-bash@example.test", ""), nil, 201)
	ck := reg.Result().Cookies()[0]
	c := parseAccess[chat](t, apiAccess(t, h, "POST", "/api/chats", `{"title":"clone test"}`, ck, 201))
	p := "/api/chats/" + c.ID
	u := parseAccess[user](t, reg)
	out := a.repoCloneTool(ctx, u, c.ID, `{"repo":"example/source","ref":"main"}`)
	var cloned cloneReceipt
	if e = json.Unmarshal([]byte(out), &cloned); e != nil || cloned.Commit != branch || cloned.Path != "/workspace/repo" || cloned.Files != 1 {
		t.Fatal(out, e)
	}
	body, _ := json.Marshal(sandboxRequest{Tool: "bash_exec", Source: cloneFixtureBash})
	got := parseAccess[sandboxResult](t, apiAccess(t, h, "POST", p+"/sandbox", string(body), ck, 200))
	if got.ExitCode != 0 || got.CloneLoaded == nil || got.CloneLoaded.Commit != branch || got.CloneLoaded.SHA256 != cloned.SHA256 || !strings.Contains(got.Stdout, "./"+filepath.ToSlash(rel)) || !strings.Contains(got.Stdout, "verified") || len(got.Files) != 0 {
		t.Fatalf("bad execution: %+v", got)
	}
	apiAccess(t, h, "DELETE", p+"/git/clone", "", ck, 204)
	m, e := a.repoCloneMeta(ctx, u, c.ID)
	if e != nil || m != nil {
		t.Fatal(m, e)
	}
}

func TestCloneUnsafeArchiveFailsClosed(t *testing.T) {
	for _, name := range []string{"root/../../escape", "root/normal.txt"} {
		var raw bytes.Buffer
		w := zip.NewWriter(&raw)
		f, _ := w.Create(name)
		_, _ = f.Write([]byte("forged"))
		_ = w.Close()
		branch := strings.Repeat("a", 40)
		tree := []gitEntry{{Path: "normal.txt", Mode: "100644", Type: "blob", SHA: blobID([]byte("expect")), Size: 6}}
		if v, _, e := normalizeClone(raw.Bytes(), branch, tree); v != nil || e == nil {
			t.Fatalf("unsafe entry accepted: %s", name)
		}
	}
}

func TestClonePATRequiresExplicitScopeWhenPublicIdentityUnknown(t *testing.T) {
	a := dummy(t)
	hits := 0
	a.client = &http.Client{Transport: artifactTransport(func(r *http.Request) (*http.Response, error) {
		hits++
		// A 403 does not prove that the repository is public.
		if r.Header.Get("Authorization") != "" {
			t.Fatal("PAT sent before repository ownership request")
		}
		return &http.Response{StatusCode: 403, Body: http.NoBody, Header: make(http.Header)}, nil
	})}
	if got, _, e := a.fetchClone(context.Background(), "example/unknown", "main", "fixture-secret", false); got != nil || e == nil || !strings.Contains(e.Error(), "/clone") || hits != 1 {
		t.Fatalf("got=%v err=%v hits=%d", got, e, hits)
	}
}

func TestCloneArchiveNeverForwardsAuthorization(t *testing.T) {
	a := dummy(t)
	calls := 0
	const pat = "fixture-secret"
	commit := strings.Repeat("a", 40)
	a.client = &http.Client{Transport: artifactTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		h := make(http.Header)
		if r.URL.Host == "api.github.com" {
			if r.Header.Get("Authorization") != "Bearer "+pat {
				t.Error("wrong GitHub API authorization")
			}
			h.Set("Location", "https://codeload.github.com/example/private/legacy.zip/"+commit+"?token=test-signed")
			return &http.Response{StatusCode: 302, Body: http.NoBody, Header: h}, nil
		}
		if r.URL.Host != "codeload.github.com" || r.Header.Get("Authorization") != "" {
			t.Error("forwarded credential or wrong archive host")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("zip-bytes")), Header: h}, nil
	})}
	b, e := a.cloneArchive(context.Background(), "example/private", commit, pat)
	if e != nil || string(b) != "zip-bytes" || calls != 2 {
		t.Fatalf("%v %q %d", e, b, calls)
	}
}

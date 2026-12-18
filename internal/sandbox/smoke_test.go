package sandbox

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func TestBrokerReadinessIsAuthenticatedAndDoesNotExecute(t *testing.T) {
	token := strings.Repeat("a", 32)
	b, e := New(t.TempDir(), token, fakeRun(func(context.Context, Input) (Result, error) { t.Fatal("readiness executed code"); return Result{}, nil }))
	if e != nil {
		t.Fatal(e)
	}
	defer b.Close()
	for _, s := range []struct {
		token  string
		status int
	}{{"wrong", 401}, {token, 204}} {
		r := httptest.NewRequest(http.MethodGet, "/ready", nil)
		r.Header.Set("Authorization", "Bearer "+s.token)
		w := httptest.NewRecorder()
		b.ServeHTTP(w, r)
		if w.Code != s.status || (w.Header().Get("X-GoLoom-Sandbox") == "offline-v1") != (w.Code == 204) {
			t.Fatal(w.Code)
		}
	}
}
func TestStartupBashRequiresCorrectPinnedWorkerOutput(t *testing.T) {
	for _, tc := range []struct {
		out  Result
		good bool
	}{{Result{Stdout: "/workspace\ngoloom-sandbox\n"}, true}, {Result{}, false}, {Result{Stdout: "ok\n"}, false}, {Result{ExitCode: 1}, false}} {
		e := SmokeBash(context.Background(), fakeRun(func(_ context.Context, i Input) (Result, error) {
			if i.Tool != "bash_exec" || len(i.Files) != 1 || !strings.Contains(i.Source, "grep -Fx") {
				t.Fatal(i)
			}
			return tc.out, nil
		}))
		if (e == nil) != tc.good {
			t.Fatalf("bad readiness for %+v", tc.out)
		}
	}
}
func TestRealRootlessOfflineBash(t *testing.T) {
	sock, image := os.Getenv("GOLOOM_TEST_ROOTLESS_SOCKET"), os.Getenv("GOLOOM_TEST_SANDBOX_IMAGE_ID")
	if sock == "" && image == "" {
		t.Skip("requires explicit test rootless Docker socket and pinned worker image ID")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	r, e := NewDocker(ctx, sock, image)
	if e != nil {
		t.Fatal(e)
	}
	if e = SmokeBash(ctx, r); e != nil {
		t.Fatal(e)
	}
}

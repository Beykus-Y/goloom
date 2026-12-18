package goloom

import (
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestUpdateStatusAndRequestSpool(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"status", "requests"} {
		if err := os.Mkdir(filepath.Join(dir, name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("GOLOOM_UPDATER_DIR", dir)
	if updaterDir() != dir || readUpdateStatus(updaterDir()).State != "idle" || readUpdateStatus("").Enabled {
		t.Fatal("incorrect updater availability")
	}
	if err := writeUpdateRequest(dir, "../escape"); err == nil {
		t.Fatal("accepted non-allowlisted request")
	}
	for i := 0; i < 2; i++ {
		if err := writeUpdateRequest(dir, "trigger"); err != nil {
			t.Fatal(err)
		}
	}
	trigger := filepath.Join(dir, "requests", "trigger")
	if got, err := os.ReadFile(trigger); err != nil || len(got) != 0 {
		t.Fatal("marker not empty", err)
	}
	if s := readUpdateStatus(dir); s.State != "queued" {
		t.Fatal(s)
	}
	old := time.Now().Add(-4 * time.Minute)
	if err := os.Chtimes(trigger, old, old); err != nil {
		t.Fatal(err)
	}
	if s := readUpdateStatus(dir); s.State != "unknown" {
		t.Fatal(s)
	}
	status := filepath.Join(dir, "status", "status.log")
	next := strings.Repeat("a", 40)
	data := fmt.Sprintf(`{"state":"updating","remote_commit":"%s","update_available":true,"updated_at":"%s","log":"Working"}`, next, time.Now().UTC().Format(time.RFC3339))
	if err := os.WriteFile(status, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	if s := readUpdateStatus(dir); s.State != "updating" || !s.UpdateAvailable || s.RemoteCommit != next {
		t.Fatal(s)
	}
	if err := os.Remove(trigger); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(status, []byte(strings.Repeat("a", 4097)), 0600); err != nil {
		t.Fatal(err)
	}
	if s := readUpdateStatus(dir); s.State != "idle" || s.Log != "" {
		t.Fatal(s)
	}
	if err := os.Symlink(status, trigger); err != nil {
		t.Fatal(err)
	}
	if err := writeUpdateRequest(dir, "trigger"); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(status); err != nil || len(got) != 4097 {
		t.Fatal("marker overwrote status signal target", err)
	}
}

func TestPostgresUpdaterPermissions(t *testing.T) {
	ctx, db, cfg := accessFixture(t)
	a, err := New(ctx, cfg, db)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	h := a.Handler()
	owner := apiAccess(t, h, "POST", "/api/auth/register", loginBody("owner@example.test", ""), nil, 201).Result().Cookies()[0]
	user := apiAccess(t, h, "POST", "/api/auth/register", loginBody("user@example.test", ""), nil, 201).Result().Cookies()[0]
	w := apiAccess(t, h, "POST", "/api/auth/register", loginBody("admin@example.test", ""), nil, 201)
	adminUser := parseAccess[struct{ ID string }](t, w)
	admin := w.Result().Cookies()[0]
	if _, err := db.Exec(ctx, "UPDATE users SET role='admin' WHERE id=$1", adminUser.ID); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "requests"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOLOOM_UPDATER_DIR", dir)
	apiAccess(t, h, "GET", "/api/version", "", nil, 200)
	apiAccess(t, h, "GET", "/api/admin/update", "", nil, 401)
	apiAccess(t, h, "GET", "/api/admin/update", "", user, 403)
	apiAccess(t, h, "POST", "/api/admin/update/check", "", user, 403)
	apiAccess(t, h, "POST", "/api/admin/update/apply", "", admin, 403)
	bad := httptest.NewRequest("POST", "/api/admin/update/apply", nil)
	bad.AddCookie(owner)
	failed := httptest.NewRecorder()
	h.ServeHTTP(failed, bad)
	if failed.Code != 403 {
		t.Fatal("origin guard missing", failed.Code)
	}
	apiAccess(t, h, "POST", "/api/admin/update/check", "", admin, 202)
	if _, err := os.Stat(filepath.Join(dir, "requests", "trigger")); !os.IsNotExist(err) {
		t.Fatal("unprivileged request queued")
	}
	apiAccess(t, h, "POST", "/api/admin/update/apply", "", owner, 202)
	if _, err := os.Stat(filepath.Join(dir, "requests", "trigger")); err != nil {
		t.Fatal(err)
	}
}

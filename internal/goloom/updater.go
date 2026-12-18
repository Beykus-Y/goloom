package goloom

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"time"
)

// Set by the deploy build, not by a client or the request spool.
var buildCommit = "unknown"
var commitPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)

type updateStatus struct {
	Enabled         bool   `json:"enabled"`
	CurrentCommit   string `json:"current_commit"`
	RemoteCommit    string `json:"remote_commit"`
	UpdateAvailable bool   `json:"update_available"`
	State           string `json:"state"`
	Log             string `json:"log"`
	UpdatedAt       string `json:"updated_at"`
}

func (a *App) registerUpdater(m *http.ServeMux) {
	m.HandleFunc("GET /api/version", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, 200, map[string]string{"version": "0.2.0", "commit": runningCommit()})
	})
	m.Handle("GET /api/admin/update", a.auth(func(w http.ResponseWriter, r *http.Request, u user) {
		if u.Role != "owner" && u.Role != "admin" {
			fail(w, 403, "Admin access required")
			return
		}
		reply(w, 200, readUpdateStatus(updaterDir()))
	}))
	for pattern, name := range map[string]string{
		"POST /api/admin/update/check": "check",
		"POST /api/admin/update/apply": "trigger",
	} {
		m.Handle(pattern, a.auth(func(w http.ResponseWriter, r *http.Request, u user) {
			if u.Role != "owner" && (u.Role != "admin" || name == "trigger") {
				fail(w, 403, "Insufficient permission for this update action")
				return
			}
			dir := updaterDir()
			if dir == "" {
				fail(w, 503, "Host updater is not configured")
				return
			}
			if err := writeUpdateRequest(dir, name); err != nil {
				fail(w, 503, "Host updater queue is not writable")
				return
			}
			s := readUpdateStatus(dir)
			s.State = "queued"
			reply(w, http.StatusAccepted, s)
		}))
	}
}

func updaterDir() string {
	dir := os.Getenv("GOLOOM_UPDATER_DIR")
	if filepath.IsAbs(dir) {
		return dir
	}
	return ""
}

func runningCommit() string {
	if commitPattern.MatchString(buildCommit) {
		return buildCommit
	}
	return "unknown"
}

func readUpdateStatus(dir string) updateStatus {
	s := updateStatus{Enabled: dir != "", CurrentCommit: runningCommit(), State: "idle"}
	if dir == "" {
		return s
	}
	path := filepath.Join(dir, "status", "status.log")
	if info, err := os.Lstat(path); err == nil && info.Mode().IsRegular() && info.Size() <= 4096 {
		if f, err := os.Open(path); err == nil {
			data, _ := io.ReadAll(io.LimitReader(f, 4097))
			f.Close()
			var host updateStatus
			if len(data) <= 4096 && json.Unmarshal(data, &host) == nil {
				switch host.State {
				case "checking", "updating", "up_to_date", "updated", "failed", "idle":
					s.State, s.Log, s.UpdatedAt = host.State, host.Log, host.UpdatedAt
				}
				if commitPattern.MatchString(host.RemoteCommit) {
					s.RemoteCommit = host.RemoteCommit
					s.UpdateAvailable = host.UpdateAvailable && s.CurrentCommit != s.RemoteCommit
				}
			}
		}
	}
	// The host takes a request only after publishing its running state. If the
	// runner died rather than publishing a final state, don't poll forever.
	if s.State == "checking" || s.State == "updating" {
		t, err := time.Parse(time.RFC3339, s.UpdatedAt)
		if err != nil || time.Since(t) > 25*time.Minute {
			s.State = "unknown"
			s.Log = "Обновление не завершилось вовремя. Проверьте журнал systemd."
		} else {
			return s
		}
	}
	for _, name := range []string{"trigger", "check"} {
		if info, err := os.Lstat(filepath.Join(dir, "requests", name)); err == nil {
			if time.Since(info.ModTime()) > 2*time.Minute {
				s.State, s.Log = "unknown", "Сервер не забрал запрос. Проверьте таймер systemd."
			} else {
				s.State = "queued"
			}
			break
		}
	}
	return s
}

func writeUpdateRequest(dir, name string) error {
	if name != "check" && name != "trigger" {
		return errors.New("invalid request")
	}
	f, err := os.OpenFile(filepath.Join(dir, "requests", name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if errors.Is(err, os.ErrExist) {
		return nil // Identical requests coalesce. Never follow or overwrite a link.
	}
	if err != nil {
		return err
	}
	return f.Close()
}

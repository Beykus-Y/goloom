package goloom

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Artifact URLs are fixed by the operator. They are never provided by the
// model, exposed in the browser, extended with request parameters or proxied.
type sandboxArtifactInfo struct {
	ID       string `json:"id"`
	Filename string `json:"filename"`
	SHA256   string `json:"sha256"`
}
type sandboxArtifact struct {
	sandboxArtifactInfo
	URL string `json:"url"`
}

const artifactDir = "goloom-deps"
const artifactMax = 1 << 20
const artifactTotal = 3 << 20

var artifactID = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,47}$`)
var artifactName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,95}$`)
var artifactHost = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]([a-z0-9-]{0,61}[a-z0-9])?$`)

func parseSandboxArtifacts(raw string) (map[string]sandboxArtifact, error) {
	m := map[string]sandboxArtifact{}
	if strings.TrimSpace(raw) == "" {
		return m, nil
	}
	bad := errors.New("GOLOOM_SANDBOX_ARTIFACTS: expected up to 16 unique id, filename, public HTTPS url and lowercase sha256 entries")
	if len(raw) > 32<<10 {
		return nil, bad
	}
	var rows []sandboxArtifact
	d := json.NewDecoder(strings.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(&rows) != nil || d.Decode(&struct{}{}) != io.EOF || rows == nil || len(rows) > 16 {
		return nil, bad
	}
	names := map[string]bool{}
	for _, a := range rows {
		u, e := url.Parse(a.URL)
		digest, de := hex.DecodeString(a.SHA256)
		if e != nil || u.Scheme != "https" || u.User != nil || u.Fragment != "" || u.Opaque != "" || u.Host != u.Hostname() || u.RawQuery != "" || u.ForceQuery || len(a.URL) > 1500 || u.Path == "" || strings.ContainsAny(a.URL, "#\\") || !artifactHost.MatchString(u.Host) || strings.HasSuffix(u.Host, ".localhost") || strings.HasSuffix(u.Host, ".local") {
			return nil, bad
		}
		if _, e := netip.ParseAddr(u.Host); e == nil {
			return nil, bad
		}
		if !artifactID.MatchString(a.ID) || !artifactName.MatchString(a.Filename) || strings.HasSuffix(a.Filename, ".") || de != nil || len(digest) != 32 || a.SHA256 != strings.ToLower(a.SHA256) || names[strings.ToLower(a.Filename)] || m[a.ID].ID != "" {
			return nil, bad
		}
		m[a.ID] = a
		names[strings.ToLower(a.Filename)] = true
	}
	return m, nil
}

type sandboxPreferences struct {
	Approval  string   `json:"approval"`
	Network   string   `json:"network"`
	Artifacts []string `json:"artifacts"`
}
type sandboxPolicy struct {
	sandboxPreferences
	Revision int64             `json:"-"`
	Pins     map[string]string `json:"-"`
}
type sandboxView struct {
	sandboxPreferences
	NetworkAvailable bool                  `json:"network_available"`
	NeedsReselection bool                  `json:"needs_reselection"`
	Available        []sandboxArtifactInfo `json:"available_artifacts"`
}

func (a *App) validSandboxPrefs(p sandboxPreferences) error {
	if p.Approval != "auto" && p.Approval != "confirm" {
		return errors.New("Выберите режим запуска: confirm или auto")
	}
	if p.Network == "offline" && len(p.Artifacts) == 0 {
		return nil
	}
	if p.Network != "artifacts" {
		return errors.New("Без сети список зависимостей должен быть пуст")
	}
	if a.sandbox == nil || len(a.cfg.sandboxArtifacts) == 0 {
		return errors.New("Каталог разрешённых сетевых зависимостей не настроен")
	}
	if len(p.Artifacts) == 0 || len(p.Artifacts) > 4 {
		return errors.New("Выберите от одной до четырёх зависимостей")
	}
	seen := map[string]bool{}
	for _, id := range p.Artifacts {
		if seen[id] || a.cfg.sandboxArtifacts[id].ID == "" {
			return errors.New("Неизвестная или повторяющаяся зависимость")
		}
		seen[id] = true
	}
	return nil
}
func (a *App) sandboxPolicy(ctx context.Context, u user, chat string) (sandboxPolicy, error) {
	var p sandboxPolicy
	err := a.db.QueryRow(ctx, `SELECT sandbox_preferences, sandbox_pref_revision,sandbox_artifact_pins FROM chats WHERE user_id=$1 AND id=$2`, u.ID, chat).Scan(&p.sandboxPreferences, &p.Revision, &p.Pins)
	return p, err
}
func (a *App) pinsFor(p sandboxPreferences) map[string]string {
	pins := map[string]string{}
	for _, id := range p.Artifacts {
		if art, ok := a.cfg.sandboxArtifacts[id]; ok {
			pins[id] = art.Filename + ":" + art.SHA256
		}
	}
	return pins
}
func (a *App) pinsMatch(p sandboxPolicy) bool {
	if len(p.Artifacts) != len(p.Pins) {
		return false
	}
	for _, id := range p.Artifacts {
		art, ok := a.cfg.sandboxArtifacts[id]
		if !ok || p.Pins[id] != art.Filename+":"+art.SHA256 {
			return false
		}
	}
	return true
}
func (a *App) sandboxPrefsHTTP(w http.ResponseWriter, r *http.Request, u user) {
	chat, ok := a.ownsChat(w, r, u)
	if !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodPut {
		var p sandboxPreferences
		if !decode(w, r, &p) {
			return
		}
		if p.Artifacts == nil {
			p.Artifacts = []string{}
		}
		if e := a.validSandboxPrefs(p); e != nil {
			fail(w, 400, e.Error())
			return
		}
		if _, e := a.db.Exec(r.Context(), `UPDATE chats SET sandbox_preferences=$3::jsonb,sandbox_pref_revision=sandbox_pref_revision+1,sandbox_artifact_pins=$4::jsonb WHERE id=$1 AND user_id=$2 AND (sandbox_preferences IS DISTINCT FROM $3::jsonb OR sandbox_artifact_pins IS DISTINCT FROM $4::jsonb)`, chat, u.ID, p, a.pinsFor(p)); e != nil {
			fail(w, 500, "Не удалось сохранить режимы песочницы")
			return
		}
	}
	p, e := a.sandboxPolicy(r.Context(), u, chat)
	if e != nil {
		fail(w, 404, "Чат не найден")
		return
	}
	list := make([]sandboxArtifactInfo, 0, len(a.cfg.sandboxArtifacts))
	for _, a := range a.cfg.sandboxArtifacts {
		list = append(list, a.sandboxArtifactInfo)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].ID < list[j].ID })
	reply(w, http.StatusOK, sandboxView{p.sandboxPreferences, a.sandbox != nil && len(list) > 0, !a.pinsMatch(p), list})
}

type sandboxSource struct {
	Name string `json:"name"`
	Data []byte `json:"data"`
}

// The production client pins a vetted public IP at dial time, disallows
// redirects and proxies, has no cookie jar, and receives no authentication.
func (a *App) sandboxDependencies(ctx context.Context, p sandboxPreferences) ([]sandboxSource, error) {
	if e := a.validSandboxPrefs(p); e != nil {
		return nil, e
	}
	if p.Network == "offline" {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var out []sandboxSource
	total := 0
	for _, id := range p.Artifacts {
		art := a.cfg.sandboxArtifacts[id]
		var raw []byte
		if cached, ok := a.artifactCache.Load(art.SHA256); ok {
			raw = cached.([]byte)
		} else {
			req, e := http.NewRequestWithContext(ctx, "GET", art.URL, nil)
			if e != nil {
				return nil, errors.New("Неверный адрес зависимости")
			}
			req.Header.Set("Accept-Encoding", "identity")
			res, e := a.client.Do(req)
			if e != nil {
				return nil, fmt.Errorf("Не удалось получить разрешённую HTTPS-зависимость %s", id)
			}
			if res.StatusCode != http.StatusOK || res.ContentLength > artifactMax || res.Header.Get("Content-Encoding") != "" && res.Header.Get("Content-Encoding") != "identity" {
				res.Body.Close()
				return nil, fmt.Errorf("Неподходящий размер, HTTP-ответ или перенаправление зависимости %s", id)
			}
			raw, e = io.ReadAll(io.LimitReader(res.Body, artifactMax+1))
			res.Body.Close()
			if e != nil || len(raw) > artifactMax {
				return nil, fmt.Errorf("Превышен размер или ошибка чтения зависимости %s", id)
			}
			if fmt.Sprintf("%x", sha256.Sum256(raw)) != art.SHA256 {
				return nil, fmt.Errorf("SHA-256 зависимости %s не совпал", id)
			}

			a.artifactCache.Store(art.SHA256, raw)
		}
		total += len(raw)
		if total > artifactTotal {
			return nil, errors.New("Суммарный размер зависимостей превышает 3 МиБ")
		}
		out = append(out, sandboxSource{artifactDir + "/" + art.Filename, raw})
	}
	return out, nil
}

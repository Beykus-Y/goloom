package goloom

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

type chat struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}
type message struct {
	ID        string      `json:"id"`
	Role      string      `json:"role"`
	Content   string      `json:"content"`
	CreatedAt time.Time   `json:"created_at"`
	Files     []fileEntry `json:"files,omitempty"`
}
type settings struct {
	Instructions string `json:"instructions"`
}
type memory struct {
	ID      string `json:"id"`
	Content string `json:"content"`
}
type provider struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Kind      string `json:"kind"`
	URL       string `json:"base_url"`
	Model     string `json:"model"`
	HasKey    bool   `json:"has_key"`
	Shared    bool   `json:"shared"`
	Shareable bool   `json:"shareable"`
}
type providerInput struct {
	provider
	APIKey *string `json:"api_key"`
}

var modelSyntax = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9/_:.-]{0,255}$`)

func (a *App) ownsChat(w http.ResponseWriter, r *http.Request, u user) (string, bool) {
	c := r.PathValue("chat")
	var found bool
	if !idValid(c) {
		fail(w, 404, "Chat not found")
		return "", false
	}
	if a.db.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM chats WHERE user_id=$1 AND id=$2)`, u.ID, c).Scan(&found) != nil {
		fail(w, 500, "Could not load chat")
		return "", false
	}
	if !found {
		fail(w, 404, "Chat not found")
		return "", false
	}
	return c, true
}
func (a *App) chats(w http.ResponseWriter, r *http.Request, u user) {
	rows, e := a.db.Query(r.Context(), `SELECT id,title FROM chats WHERE user_id=$1 ORDER BY created_at DESC LIMIT 300`, u.ID)
	if e != nil {
		fail(w, 500, "Could not load chats")
		return
	}
	defer rows.Close()
	list := make([]chat, 0)
	for rows.Next() {
		var c chat
		if rows.Scan(&c.ID, &c.Title) != nil {
			fail(w, 500, "Could not load chats")
			return
		}
		list = append(list, c)
	}
	if rows.Err() != nil {
		fail(w, 500, "Could not load chats")
		return
	}
	reply(w, 200, list)
}
func (a *App) createChat(w http.ResponseWriter, r *http.Request, u user) {
	var c chat
	if !decode(w, r, &c) {
		return
	}
	c.Title = strings.TrimSpace(c.Title)
	if c.Title == "" {
		c.Title = "New chat"
	}
	if len(c.Title) > 160 {
		fail(w, 400, "Title is too long")
		return
	}
	c.ID = id()
	tag, e := a.db.Exec(r.Context(), `INSERT INTO chats(id,user_id,title) SELECT $1,$2,$3 WHERE (SELECT count(*) FROM chats WHERE user_id=$2)<300`, c.ID, u.ID, c.Title)
	if e != nil {
		fail(w, 500, "Could not create chat")
		return
	}
	if tag.RowsAffected() != 1 {
		fail(w, 409, "Chat limit reached")
		return
	}
	reply(w, 201, c)
}
func (a *App) deleteChat(w http.ResponseWriter, r *http.Request, u user) {
	c, ok := a.ownsChat(w, r, u)
	if !ok {
		return
	}
	unlock := a.lockWorkspace(c)
	defer unlock()
	if _, loaded := a.chatRuns.LoadOrStore(c, true); loaded {
		fail(w, 409, "Chat has a request in progress")
		return
	}
	defer a.chatRuns.Delete(c)
	if e := a.workspace.RemoveAll(u.ID + "/" + c); e != nil {
		fail(w, 500, "Could not remove chat files")
		return
	}
	if _, e := a.db.Exec(r.Context(), `DELETE FROM chats WHERE user_id=$1 AND id=$2`, u.ID, c); e != nil {
		fail(w, 500, "Could not remove chat")
		return
	}
	w.WriteHeader(204)
}
func (a *App) messages(w http.ResponseWriter, r *http.Request, u user) {
	c, ok := a.ownsChat(w, r, u)
	if !ok {
		return
	}
	rows, e := a.db.Query(r.Context(), `SELECT id,role,content,created_at,assistant_files FROM (SELECT seq,id,role,content,created_at,assistant_files FROM messages WHERE chat_id=$1 ORDER BY seq DESC LIMIT 200) recent ORDER BY seq`, c)
	if e != nil {
		fail(w, 500, "Could not load messages")
		return
	}
	defer rows.Close()
	list := make([]message, 0)
	for rows.Next() {
		var msg message
		var files []byte
		if rows.Scan(&msg.ID, &msg.Role, &msg.Content, &msg.CreatedAt, &files) != nil || json.Unmarshal(files, &msg.Files) != nil {
			fail(w, 500, "Could not load messages")
			return
		}
		list = append(list, msg)
	}
	if rows.Err() != nil {
		fail(w, 500, "Could not load messages")
		return
	}
	reply(w, 200, list)
}
func (a *App) settings(w http.ResponseWriter, r *http.Request, u user) {
	var s settings
	if r.Method == "PUT" {
		if !decode(w, r, &s) {
			return
		}
		if len(s.Instructions) > 8000 {
			fail(w, 400, "Instructions are too long")
			return
		}
		if _, e := a.db.Exec(r.Context(), `UPDATE users SET instructions=$1 WHERE id=$2`, s.Instructions, u.ID); e != nil {
			fail(w, 500, "Could not save settings")
			return
		}
	} else if a.db.QueryRow(r.Context(), `SELECT instructions FROM users WHERE id=$1`, u.ID).Scan(&s.Instructions) != nil {
		fail(w, 500, "Could not load settings")
		return
	}
	reply(w, 200, s)
}
func (a *App) memory(w http.ResponseWriter, r *http.Request, u user) {
	switch r.Method {
	case "POST":
		var m memory
		if !decode(w, r, &m) {
			return
		}
		m.Content = strings.TrimSpace(m.Content)
		if len(m.Content) == 0 || len(m.Content) > 2000 {
			fail(w, 400, "Memory must be 1–2000 bytes")
			return
		}
		m.ID = id()
		tag, e := a.db.Exec(r.Context(), `INSERT INTO memories(id,user_id,content) SELECT $1,$2,$3 WHERE (SELECT count(*) FROM memories WHERE user_id=$2)<100`, m.ID, u.ID, m.Content)
		if e != nil {
			fail(w, 500, "Could not save memory")
			return
		}
		if tag.RowsAffected() != 1 {
			fail(w, 409, "Memory limit reached")
			return
		}
		reply(w, 201, m)
	case "DELETE":
		tag, e := a.db.Exec(r.Context(), `DELETE FROM memories WHERE user_id=$1 AND id=$2`, u.ID, r.PathValue("id"))
		if e != nil {
			fail(w, 500, "Could not remove memory")
			return
		}
		if tag.RowsAffected() != 1 {
			fail(w, 404, "Memory not found")
			return
		}
		w.WriteHeader(204)
	default:
		rows, e := a.db.Query(r.Context(), `SELECT id,content FROM memories WHERE user_id=$1 ORDER BY created_at DESC LIMIT 100`, u.ID)
		if e != nil {
			fail(w, 500, "Could not load memory")
			return
		}
		defer rows.Close()
		list := make([]memory, 0)
		for rows.Next() {
			var m memory
			if rows.Scan(&m.ID, &m.Content) != nil {
				fail(w, 500, "Could not load memory")
				return
			}
			list = append(list, m)
		}
		if rows.Err() != nil {
			fail(w, 500, "Could not load memory")
			return
		}
		reply(w, 200, list)
	}
}
func (a *App) associated(owner, prov, endpoint string) []byte {
	return []byte("goloom/prov/v1\x00" + owner + "\x00" + prov + "\x00" + endpoint)
}
func (a *App) seal(owner, prov, endpoint, key string) ([]byte, error) {
	nonce := make([]byte, a.gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return a.gcm.Seal(nonce, nonce, []byte(key), a.associated(owner, prov, endpoint)), nil
}
func (a *App) open(owner, prov, endpoint string, blob []byte) (string, error) {
	n := a.gcm.NonceSize()
	if len(blob) < n {
		return "", errors.New("invalid ciphertext")
	}
	p, e := a.gcm.Open(nil, blob[:n], blob[n:], a.associated(owner, prov, endpoint))
	return string(p), e
}
func (a *App) providers(w http.ResponseWriter, r *http.Request, u user) {
	rows, e := a.db.Query(r.Context(), `SELECT id,name,kind,base_url,model,true AS has_key,false AS shared,secret FROM providers WHERE user_id=$1
 UNION ALL SELECT g.id,p.name,p.kind,'',p.model,false,true,NULL::bytea
 FROM provider_grants g JOIN providers p ON p.id=g.provider_id JOIN users o ON o.id=g.owner_id JOIN users target ON target.id=g.recipient_id
 WHERE target.id=$1 AND `+activeGrantSQL+`
 ORDER BY shared,name,id LIMIT 230`, u.ID)
	if e != nil {
		fail(w, 500, "Could not load providers")
		return
	}
	defer rows.Close()
	list := make([]provider, 0)
	for rows.Next() {
		var p provider
		var blob []byte
		if rows.Scan(&p.ID, &p.Name, &p.Kind, &p.URL, &p.Model, &p.HasKey, &p.Shared, &blob) != nil {
			fail(w, 500, "Could not load providers")
			return
		}
		if u.Role == "owner" && !p.Shared {
			k, e := a.open(u.ID, p.ID, p.URL, blob)
			endpoint, valid := a.endpoint(p.Kind, p.URL)
			p.Shareable = e == nil && valid == nil && endpoint == p.URL && providerShareable(p.Kind, p.URL, k)
		}

		list = append(list, p)
	}
	if rows.Err() != nil {
		fail(w, 500, "Could not load providers")
		return
	}
	reply(w, 200, list)
}

var defaults = map[string]string{
	"deepseek":   "https://api.deepseek.com/v1",
	"openrouter": "https://openrouter.ai/api/v1",
	"alibaba":    "https://coding-intl.dashscope.aliyuncs.com/v1",
}

type providerConfigError struct{ code, message string }

func (e *providerConfigError) Error() string { return e.message }
func failProvider(w http.ResponseWriter, err error) {
	var p *providerConfigError
	if errors.As(err, &p) {
		reply(w, 400, map[string]string{"error": p.message, "code": p.code})
		return
	}
	fail(w, 400, err.Error())
}

const anthropicKind = "anthropic_compatible"
const anthropicOfficial = "https://api.anthropic.com/v1"

func (a *App) endpoint(kind, raw string) (string, error) {
	if kind == "alibaba" {
		if a.cfg.alibabaURL == "" {
			return defaults[kind], nil
		}
		return a.approvedEndpoint(a.cfg.alibabaURL, kind)
	}
	if fixed, ok := defaults[kind]; ok {
		return fixed, nil
	}
	switch kind {
	case "custom":
		return a.approvedEndpoint(raw, kind)
	case anthropicKind:
		if strings.TrimSpace(raw) == "" {
			return anthropicOfficial, nil
		}
		normalized, e := a.approvedEndpoint(raw, kind)
		if e != nil {
			return "", e
		}
		// A Messages API base can be entered as the host, a proxy prefix,
		// the versioned base URL, or the complete /v1/messages URL.
		u, _ := url.Parse(normalized)
		if strings.HasSuffix(u.Path, "/v1/messages") {
			u.Path = strings.TrimSuffix(u.Path, "/messages")
		}
		if !strings.HasSuffix(u.Path, "/v1") {
			u.Path += "/v1"
		}
		return u.String(), nil
	default:
		return "", &providerConfigError{"invalid_provider_kind", "Unsupported provider kind"}
	}
}
func knownTokenPlanHost(host string) bool {
	switch strings.TrimSuffix(strings.ToLower(host), ".") {
	case "coding.dashscope.aliyuncs.com", "coding-intl.dashscope.aliyuncs.com", "token-plan.ap-southeast-1.maas.aliyuncs.com", "token-plan.cn-beijing.maas.aliyuncs.com":
		return true
	default:
		return false
	}
}
func (a *App) approvedEndpoint(raw string, kind string) (string, error) {
	u, e := url.Parse(strings.TrimRight(strings.TrimSpace(raw), "/"))
	if e != nil || len(raw) > 512 || u.Scheme != "https" || u.Hostname() == "" || u.Opaque != "" || u.Port() != "" || !strings.EqualFold(u.Host, u.Hostname()) || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawFragment != "" || u.RawPath != "" || strings.Contains(u.Path, "..") || strings.Contains(u.Path, "//") || strings.ContainsAny(u.Path, "\\\x00\r\n\t") {
		return "", &providerConfigError{"invalid_provider_url", "Enter a valid HTTPS base URL without a port, credentials, query, or fragment"}
	}
	host := strings.ToLower(u.Hostname())
	if _, e := netip.ParseAddr(host); e == nil {
		return "", &providerConfigError{"provider_host_not_allowed", "Provider must use a public DNS hostname, not an IP literal"}
	}
	if host == "localhost" || strings.HasSuffix(host, ".localhost") || !strings.Contains(host, ".") {
		return "", &providerConfigError{"provider_host_not_allowed", "Provider must use a public DNS hostname"}
	}
	unrestricted := a.cfg.allowAnyProviderURL && (kind == "custom" || kind == anthropicKind)
	if !unrestricted && !a.cfg.customHosts[host] && !(kind == "alibaba" && knownTokenPlanHost(host)) && !(kind == anthropicKind && host == "api.anthropic.com") {
		return "", &providerConfigError{"provider_host_not_allowed", "Provider hostname is not on the server allowlist (CUSTOM_PROVIDER_HOSTS)"}
	}
	return u.String(), nil
}
func (a *App) saveProvider(w http.ResponseWriter, r *http.Request, u user) {
	var v providerInput
	if !decode(w, r, &v) {
		return
	}
	v.Name = strings.TrimSpace(v.Name)
	v.Model = strings.TrimSpace(v.Model)
	if v.Name == "" || len(v.Name) > 100 || !modelSyntax.MatchString(v.Model) {
		fail(w, 400, "Invalid provider name or model")
		return
	}
	endpoint, e := a.endpoint(v.Kind, v.URL)
	if e != nil {
		failProvider(w, e)
		return
	}
	v.URL = endpoint
	pid := r.PathValue("id")
	if r.Method == "POST" {
		pid = id()
	}
	v.ID = pid
	var blob []byte
	if v.APIKey != nil {
		key := strings.TrimSpace(*v.APIKey)
		if key == "" {
			failProvider(w, &providerConfigError{"provider_api_key_required", "API key is required"})
			return
		}
		if len(key) > 4096 || strings.IndexFunc(key, func(r rune) bool { return r < 33 || r > 126 }) >= 0 {
			failProvider(w, &providerConfigError{"invalid_provider_api_key", "API key contains unsupported characters or exceeds the size limit"})
			return
		}
		blob, e = a.seal(u.ID, pid, v.URL, key)
		if e != nil {
			fail(w, 500, "Could not protect API key")
			return
		}
	}
	ctx := r.Context()
	if r.Method == "POST" {
		if blob == nil {
			failProvider(w, &providerConfigError{"provider_api_key_required", "API key is required"})
			return
		}
		tag, e := a.db.Exec(ctx, `INSERT INTO providers(id,user_id,name,kind,base_url,model,secret) SELECT $1,$2,$3,$4,$5,$6,$7 WHERE (SELECT count(*) FROM providers WHERE user_id=$2)<30`, pid, u.ID, v.Name, v.Kind, v.URL, v.Model, blob)
		if e != nil {
			fail(w, 500, "Could not save provider")
			return
		}
		if tag.RowsAffected() != 1 {
			fail(w, 409, "Provider limit reached")
			return
		}
	} else {
		if !idValid(pid) {
			fail(w, 404, "Provider not found")
			return
		}
		tx, e := a.db.Begin(ctx)
		if e != nil {
			fail(w, 500, "Could not update provider")
			return
		}
		defer tx.Rollback(ctx)
		var before, beforeKind string
		var previous []byte
		if e = tx.QueryRow(ctx, `SELECT base_url,kind,secret FROM providers WHERE id=$1 AND user_id=$2 FOR UPDATE`, pid, u.ID).Scan(&before, &beforeKind, &previous); e != nil {
			if errors.Is(e, pgx.ErrNoRows) {
				fail(w, 404, "Provider not found")
			} else {
				fail(w, 500, "Could not update provider")
			}
			return
		}
		if blob == nil {
			if before != v.URL || beforeKind != v.Kind {
				failProvider(w, &providerConfigError{"provider_api_key_required", "Supply a key when changing provider kind or endpoint"})
				return
			}
			blob = previous
		}
		if _, e = tx.Exec(ctx, `UPDATE providers SET name=$1,kind=$2,base_url=$3,model=$4,secret=$5,config_revision=CASE WHEN kind<>$2 OR base_url<>$3 OR model<>$4 OR secret<>$5 THEN config_revision+1 ELSE config_revision END WHERE id=$6 AND user_id=$7`, v.Name, v.Kind, v.URL, v.Model, blob, pid, u.ID); e == nil {
			e = tx.Commit(ctx)
		}
		if e != nil {
			fail(w, 500, "Could not update provider")
			return
		}
	}
	v.HasKey = true
	if u.Role == "owner" {
		k, e := a.open(u.ID, v.ID, v.URL, blob)
		v.Shareable = e == nil && providerShareable(v.Kind, v.URL, k)
	}
	code := 200
	if r.Method == "POST" {
		code = 201
	}
	reply(w, code, v.provider)
}
func (a *App) deleteProvider(w http.ResponseWriter, r *http.Request, u user) {
	tag, e := a.db.Exec(r.Context(), `DELETE FROM providers WHERE user_id=$1 AND id=$2`, u.ID, r.PathValue("id"))
	if e != nil {
		fail(w, 500, "Could not remove provider")
		return
	}
	if tag.RowsAffected() != 1 {
		fail(w, 404, "Provider not found")
		return
	}
	w.WriteHeader(204)
}
func unavailable(status int) error { return fmt.Errorf("Model provider returned HTTP %d", status) }

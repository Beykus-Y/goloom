package goloom

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/mail"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"golang.org/x/crypto/bcrypt"
)

type user struct {
	ID    string `json:"id"`
	Email string `json:"email"`
}
type credentials struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}
type claim struct {
	Subject string `json:"sub"`
	ID      string `json:"jti"`
	Expires int64  `json:"exp"`
}

const lifetime = 24 * time.Hour
const jwtHeader = "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9"

func id() string {
	var b [16]byte
	_, err := rand.Read(b[:])
	if err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}
func idValid(s string) bool {
	if len(s) != 32 {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func reply(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
func fail(w http.ResponseWriter, code int, msg string) {
	reply(w, code, map[string]string{"error": msg})
}
func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	media, _, e := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if e != nil || media != "application/json" {
		fail(w, 415, "Expected application/json")
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, 96<<10)
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if d.Decode(v) != nil || d.Decode(&struct{}{}) != io.EOF {
		fail(w, 400, "Invalid JSON")
		return false
	}
	return true
}
func (a *App) mac(s string) []byte {
	m := hmac.New(sha256.New, a.cfg.sessionKey)
	m.Write([]byte(s))
	return m.Sum(nil)
}
func (a *App) token(c claim) string {
	p, _ := json.Marshal(c)
	b := jwtHeader + "." + base64.RawURLEncoding.EncodeToString(p)
	return b + "." + base64.RawURLEncoding.EncodeToString(a.mac(b))
}
func (a *App) parse(token string) (claim, bool) {
	var c claim
	if len(token) > 1024 {
		return c, false
	}
	s := strings.Split(token, ".")
	if len(s) != 3 || s[0] != jwtHeader {
		return c, false
	}
	sig, e := base64.RawURLEncoding.DecodeString(s[2])
	if e != nil || !hmac.Equal(sig, a.mac(s[0]+"."+s[1])) {
		return c, false
	}
	b, e := base64.RawURLEncoding.DecodeString(s[1])
	if e != nil || json.Unmarshal(b, &c) != nil || !idValid(c.ID) || !idValid(c.Subject) || c.Expires <= time.Now().Unix() {
		return c, false
	}
	return c, true
}
func (a *App) cookie(token string, maxAge int) *http.Cookie {
	return &http.Cookie{Name: "goloom_session", Value: token, Path: "/", Secure: !a.cfg.insecure, HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: maxAge}
}
func (a *App) claimRequest(r *http.Request) (claim, bool) {
	ck, err := r.Cookie("goloom_session")
	if err != nil {
		return claim{}, false
	}
	return a.parse(ck.Value)
}
func (a *App) auth(f func(http.ResponseWriter, *http.Request, user)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, ok := a.claimRequest(r)
		if !ok {
			fail(w, 401, "Sign in required")
			return
		}
		var u user
		e := a.db.QueryRow(r.Context(), `SELECT u.id,u.email FROM sessions s JOIN users u ON u.id=s.user_id WHERE s.id=$1 AND s.user_id=$2 AND s.expires_at>now()`, c.ID, c.Subject).Scan(&u.ID, &u.Email)
		if e != nil {
			fail(w, 401, "Sign in required")
			return
		}
		f(w, r, u)
	})
}
func (a *App) newSession(w http.ResponseWriter, r *http.Request, u user, status int) {
	c := claim{Subject: u.ID, ID: id(), Expires: time.Now().Add(lifetime).Unix()}
	tx, e := a.db.Begin(r.Context())
	if e != nil {
		fail(w, 500, "Could not start session")
		return
	}
	defer tx.Rollback(r.Context())
	if _, e = tx.Exec(r.Context(), `DELETE FROM sessions WHERE user_id=$1 AND expires_at<=now()`, u.ID); e == nil {
		_, e = tx.Exec(r.Context(), `INSERT INTO sessions(id,user_id,expires_at) VALUES($1,$2,$3)`, c.ID, u.ID, time.Unix(c.Expires, 0))
	}
	if e == nil {
		e = tx.Commit(r.Context())
	}
	if e != nil {
		fail(w, 500, "Could not start session")
		return
	}
	http.SetCookie(w, a.cookie(a.token(c), int(lifetime.Seconds())))
	reply(w, status, u)
}
func (a *App) logout(w http.ResponseWriter, r *http.Request, u user) {
	c, _ := a.claimRequest(r)
	if _, e := a.db.Exec(r.Context(), `DELETE FROM sessions WHERE id=$1 AND user_id=$2`, c.ID, u.ID); e != nil {
		fail(w, 500, "Could not end session")
		return
	}
	http.SetCookie(w, a.cookie("", -1))
	w.WriteHeader(204)
}
func inputCreds(w http.ResponseWriter, r *http.Request) (credentials, bool) {
	var c credentials
	if !decode(w, r, &c) {
		return c, false
	}
	c.Email = strings.ToLower(strings.TrimSpace(c.Email))
	addr, e := mail.ParseAddress(c.Email)
	if e != nil || addr.Address != c.Email || len(c.Email) > 254 || len(c.Password) > 72 || len(c.Password) < 12 {
		fail(w, 400, "Use a valid email address and a password of 12 to 72 bytes")
		return c, false
	}
	return c, true
}

type authWindow struct {
	expires  time.Time
	attempts uint16
}
type authLimiter struct {
	mu        sync.Mutex
	windows   map[string]authWindow
	nextSweep time.Time
}

func (l *authLimiter) allow(now time.Time, key string, limit uint16, ttl time.Duration) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.windows == nil {
		l.windows = make(map[string]authWindow)
	}
	if !now.Before(l.nextSweep) {
		for k, v := range l.windows {
			if !now.Before(v.expires) {
				delete(l.windows, k)
			}
		}
		l.nextSweep = now.Add(time.Minute)
	}
	w, exists := l.windows[key]
	if !exists && len(l.windows) >= 8192 {
		return false
	}
	if !exists || !now.Before(w.expires) {
		w = authWindow{expires: now.Add(ttl)}
	}
	if w.attempts >= limit {
		return false
	}
	w.attempts++
	l.windows[key] = w
	return true
}
func (a *App) authPermit(w http.ResponseWriter, r *http.Request, email string) bool {
	now := time.Now()
	remote, _, e := net.SplitHostPort(r.RemoteAddr)
	if e != nil {
		remote = "unknown"
	}
	if !a.limiter.allow(now, "remote:"+remote, 100, time.Minute) || !a.limiter.allow(now, "email:"+hex.EncodeToString(a.mac(email)), 15, 10*time.Minute) {
		w.Header().Set("Retry-After", "600")
		fail(w, 429, "Too many authentication attempts")
		return false
	}
	select {
	case a.authSlots <- struct{}{}:
		return true
	default:
		w.Header().Set("Retry-After", "3")
		fail(w, 429, "Too many authentication attempts")
		return false
	}
}
func (a *App) register(w http.ResponseWriter, r *http.Request) {
	if !a.cfg.registration {
		fail(w, 403, "Registration is disabled")
		return
	}
	c, ok := inputCreds(w, r)
	if !ok || !a.authPermit(w, r, c.Email) {
		return
	}
	defer func() { <-a.authSlots }()
	hash, e := bcrypt.GenerateFromPassword([]byte(c.Password), 12)
	if e != nil {
		fail(w, 500, "Registration failed")
		return
	}
	u := user{ID: id(), Email: c.Email}
	_, e = a.db.Exec(r.Context(), `INSERT INTO users (id,email,password_hash) VALUES ($1,$2,$3)`, u.ID, u.Email, hash)
	if e != nil {
		var pe *pgconn.PgError
		if errors.As(e, &pe) && pe.Code == "23505" {
			fail(w, 409, "Could not register with that email")
		} else {
			fail(w, 500, "Registration failed")
		}
		return
	}
	a.newSession(w, r, u, 201)
}

var decoyHash, _ = bcrypt.GenerateFromPassword([]byte("not-an-authentic-password"), 12)

func (a *App) login(w http.ResponseWriter, r *http.Request) {
	c, ok := inputCreds(w, r)
	if !ok || !a.authPermit(w, r, c.Email) {
		return
	}
	defer func() { <-a.authSlots }()
	u := user{Email: c.Email}
	hash := decoyHash
	err := a.db.QueryRow(r.Context(), `SELECT id,password_hash FROM users WHERE email=$1`, c.Email).Scan(&u.ID, &hash)
	if bcrypt.CompareHashAndPassword(hash, []byte(c.Password)) != nil || err != nil {
		fail(w, 401, "Incorrect email or password")
		return
	}
	a.newSession(w, r, u, 200)
}

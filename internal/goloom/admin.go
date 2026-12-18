package goloom

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
)

const accessLockSQL = `SELECT pg_advisory_xact_lock(42107482)`

var errOwnerMigration = errors.New("legacy owner could not be determined: set GOLOOM_OWNER_EMAIL to the exact existing owner email before restarting")

func (a *App) migrateAccess(ctx context.Context, tx pgx.Tx) error {
	for _, q := range []string{
		accessLockSQL,
		`ALTER TABLE users ADD COLUMN IF NOT EXISTS role text NOT NULL DEFAULT 'user' CHECK(role IN ('owner','admin','user'))`,
		`ALTER TABLE users ADD COLUMN IF NOT EXISTS blocked boolean NOT NULL DEFAULT false`,
		`ALTER TABLE users ADD COLUMN IF NOT EXISTS session_generation bigint NOT NULL DEFAULT 0`,
		`ALTER TABLE sessions ADD COLUMN IF NOT EXISTS generation bigint NOT NULL DEFAULT 0`,
		`ALTER TABLE providers ADD COLUMN IF NOT EXISTS config_revision bigint NOT NULL DEFAULT 0`,
		`CREATE UNIQUE INDEX IF NOT EXISTS single_owner ON users(role) WHERE role='owner'`,
		`CREATE TABLE IF NOT EXISTS invites (id text PRIMARY KEY, code_hash bytea UNIQUE NOT NULL, creator_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE, role text NOT NULL CHECK(role IN ('admin','user')), expires_at timestamptz, created_at timestamptz NOT NULL DEFAULT now(), max_uses int CHECK(max_uses BETWEEN 1 AND 100), uses bigint NOT NULL DEFAULT 0, used_at timestamptz, used_by text REFERENCES users(id) ON DELETE SET NULL, revoked_at timestamptz)`,
		`CREATE TABLE IF NOT EXISTS provider_grants (id text PRIMARY KEY, provider_id text NOT NULL REFERENCES providers(id) ON DELETE CASCADE, provider_revision bigint NOT NULL, recipient_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE, owner_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE, expires_at timestamptz, created_at timestamptz NOT NULL DEFAULT now(), revoked_at timestamptz, CHECK(recipient_id<>owner_id))`,
		`CREATE TABLE IF NOT EXISTS invite_registrations (invite_id text NOT NULL REFERENCES invites(id) ON DELETE CASCADE, user_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE, registered_at timestamptz NOT NULL DEFAULT clock_timestamp(), PRIMARY KEY(invite_id,user_id))`,
		`CREATE INDEX IF NOT EXISTS invite_registrations_time ON invite_registrations(invite_id,registered_at DESC,user_id)`,
		`CREATE INDEX IF NOT EXISTS provider_grants_recipient ON provider_grants(recipient_id) WHERE revoked_at IS NULL`,
	} {
		if _, e := tx.Exec(ctx, q); e != nil {
			return e
		}
	}
	var num int
	var hasOwner bool
	if e := tx.QueryRow(ctx, `SELECT count(*),coalesce(bool_or(role='owner'),false) FROM users`).Scan(&num, &hasOwner); e != nil {
		return e
	}
	if num == 0 || hasOwner {
		return nil
	}
	if a.cfg.ownerEmail != "" {
		tag, e := tx.Exec(ctx, `UPDATE users SET role='owner',blocked=false WHERE email=$1`, a.cfg.ownerEmail)
		if e != nil {
			return e
		}
		if tag.RowsAffected() != 1 {
			return errOwnerMigration
		}
		return nil
	}
	if num != 1 {
		return errOwnerMigration
	}
	_, e := tx.Exec(ctx, `UPDATE users SET role='owner',blocked=false`)
	return e
}

type adminUser struct {
	ID      string `json:"id"`
	Email   string `json:"email"`
	Role    string `json:"role"`
	Blocked bool   `json:"blocked"`
}
type inviteRegistration struct {
	UserID       string    `json:"user_id"`
	Email        string    `json:"email"`
	RegisteredAt time.Time `json:"registered_at"`
}
type invite struct {
	ID            string               `json:"id"`
	Role          string               `json:"role"`
	ExpiresAt     *time.Time           `json:"expires_at"`
	CreatedAt     time.Time            `json:"created_at"`
	UsedAt        *time.Time           `json:"used_at"`
	UsedBy        *string              `json:"used_by"`
	UsedByEmail   *string              `json:"used_by_email"`
	RevokedAt     *time.Time           `json:"revoked_at"`
	Uses          int64                `json:"uses"`
	MaxUses       *int                 `json:"max_uses"`
	Registrations []inviteRegistration `json:"registrations"`
	Code          string               `json:"code,omitempty"`
}

func inviteDigest(code string) []byte { sum := sha256.Sum256([]byte(code)); return sum[:] }
func validInviteCode(code string) bool {
	b, e := base64.RawURLEncoding.Strict().DecodeString(code)
	return len(code) == 43 && e == nil && len(b) == 32
}
func newInviteCode() (string, error) {
	var b [32]byte
	if _, e := rand.Read(b[:]); e != nil {
		return "", e
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
}
func expiry(hours *int) (*time.Time, bool) {
	if hours == nil {
		return nil, true
	}
	if *hours < 1 || *hours > 720 {
		return nil, false
	}
	exp := time.Now().UTC().Add(time.Duration(*hours) * time.Hour)
	return &exp, true
}
func (a *App) registerAdmin(m *http.ServeMux) {
	m.Handle("GET /api/admin/users", a.admin(false, a.adminUsers))
	m.Handle("PATCH /api/admin/users/{id}", a.admin(false, a.adminUserPatch))
	m.Handle("POST /api/admin/users/{id}/reset-sessions", a.admin(false, a.adminUserPatch))
	m.Handle("GET /api/admin/invites", a.admin(false, a.invites))
	m.Handle("GET /api/admin/invites/{id}/registrations", a.admin(false, a.inviteRegistrations))
	m.Handle("POST /api/admin/invites", a.admin(false, a.invites))
	m.Handle("DELETE /api/admin/invites/{id}", a.admin(false, a.invites))
	m.Handle("GET /api/admin/grants", a.admin(true, a.grants))
	m.Handle("POST /api/admin/grants", a.admin(true, a.grants))
	m.Handle("DELETE /api/admin/grants/{id}", a.admin(true, a.grants))
}
func (a *App) admin(ownerOnly bool, f func(http.ResponseWriter, *http.Request, user)) http.Handler {
	return a.auth(func(w http.ResponseWriter, r *http.Request, u user) {
		if u.Role != "owner" && (ownerOnly || u.Role != "admin") {
			fail(w, 403, "Access denied")
			return
		}
		f(w, r, u)
	})
}

// Serializes privileged writes with first account registration, role changes and invite use.
func (a *App) adminTx(w http.ResponseWriter, r *http.Request, u user) (pgx.Tx, bool) {
	ctx := r.Context()
	tx, e := a.db.Begin(ctx)
	if e != nil {
		fail(w, 500, "Could not start administration request")
		return nil, false
	}
	if _, e = tx.Exec(ctx, accessLockSQL); e != nil {
		tx.Rollback(ctx)
		fail(w, 500, "Could not start administration request")
		return nil, false
	}
	var current bool
	e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM users u JOIN sessions s ON s.user_id=u.id AND s.generation=u.session_generation WHERE u.id=$1 AND u.role=$2 AND u.session_generation=$3 AND NOT u.blocked AND s.id=$4 AND s.expires_at>now())`, u.ID, u.Role, u.generation, u.sessionID).Scan(&current)
	if e != nil || !current {
		tx.Rollback(ctx)
		fail(w, 403, "Access denied")
		return nil, false
	}
	return tx, true
}
func (a *App) adminUsers(w http.ResponseWriter, r *http.Request, u user) {
	rows, e := a.db.Query(r.Context(), `SELECT id,email,role,blocked FROM users ORDER BY email,id LIMIT 1000`)
	if e != nil {
		fail(w, 500, "Could not load users")
		return
	}
	defer rows.Close()
	list := []adminUser{}
	for rows.Next() {
		var v adminUser
		if rows.Scan(&v.ID, &v.Email, &v.Role, &v.Blocked) != nil {
			fail(w, 500, "Could not load users")
			return
		}
		list = append(list, v)
	}
	if rows.Err() != nil {
		fail(w, 500, "Could not load users")
		return
	}
	reply(w, 200, list)
}
func (a *App) adminUserPatch(w http.ResponseWriter, r *http.Request, u user) {
	var in struct {
		Role    *string `json:"role"`
		Blocked *bool   `json:"blocked"`
	}
	target := r.PathValue("id")
	if !idValid(target) {
		fail(w, 404, "User not found")
		return
	}
	if r.Method == "PATCH" {
		if !decode(w, r, &in) {
			return
		}
		if in.Blocked == nil && in.Role == nil {
			fail(w, 400, "No user changes provided")
			return
		}
		if in.Role != nil && (*in.Role != "admin" && *in.Role != "user" || u.Role != "owner") {
			fail(w, 403, "Role changes require the owner and a valid target role")
			return
		}
	}
	tx, ok := a.adminTx(w, r, u)
	if !ok {
		return
	}
	ctx := r.Context()
	defer tx.Rollback(ctx)
	var t adminUser
	err := tx.QueryRow(ctx, `SELECT id,email,role,blocked FROM users WHERE id=$1 FOR UPDATE`, target).Scan(&t.ID, &t.Email, &t.Role, &t.Blocked)
	if errors.Is(err, pgx.ErrNoRows) {
		fail(w, 404, "User not found")
		return
	}
	if err != nil {
		fail(w, 500, "Could not load user")
		return
	}
	if t.Role == "owner" || u.Role == "admin" && t.Role != "user" {
		fail(w, 403, "Cannot manage this account")
		return
	}
	changes := r.Method == "POST"
	if in.Role != nil && *in.Role != t.Role {
		changes = true
		t.Role = *in.Role
	}
	if in.Blocked != nil && *in.Blocked != t.Blocked {
		changes = true
		t.Blocked = *in.Blocked
	}
	if changes {
		if _, err = tx.Exec(ctx, `UPDATE users SET role=$1,blocked=$2,session_generation=session_generation+1 WHERE id=$3`, t.Role, t.Blocked, t.ID); err == nil {
			_, err = tx.Exec(ctx, `DELETE FROM sessions WHERE user_id=$1`, t.ID)
		}
		if err != nil {
			fail(w, 500, "Could not save user")
			return
		}
	}
	if err = tx.Commit(ctx); err != nil {
		fail(w, 500, "Could not save user")
		return
	}
	if r.Method == "POST" {
		w.WriteHeader(204)
		return
	}
	reply(w, 200, t)
}
func (a *App) invites(w http.ResponseWriter, r *http.Request, u user) {
	ctx := r.Context()
	if r.Method == "GET" {
		rows, e := a.db.Query(ctx, `SELECT i.id,i.role,i.expires_at,i.created_at,i.used_at,i.revoked_at,i.used_by,u.email,i.uses,i.max_uses,
   COALESCE((SELECT jsonb_agg(records) FROM (
     SELECT ir.user_id,registered.email,ir.registered_at FROM invite_registrations ir JOIN users registered ON registered.id=ir.user_id
     WHERE ir.invite_id=i.id ORDER BY ir.registered_at DESC,ir.user_id LIMIT 100
   ) records),'[]'::jsonb)
   FROM invites i LEFT JOIN users u ON u.id=i.used_by WHERE $1='owner' OR i.role='user' ORDER BY i.created_at DESC LIMIT 300`, u.Role)
		if e != nil {
			fail(w, 500, "Could not load invitations")
			return
		}
		defer rows.Close()
		list := []invite{}
		for rows.Next() {
			var i invite
			var raw []byte
			if rows.Scan(&i.ID, &i.Role, &i.ExpiresAt, &i.CreatedAt, &i.UsedAt, &i.RevokedAt, &i.UsedBy, &i.UsedByEmail, &i.Uses, &i.MaxUses, &raw) != nil || json.Unmarshal(raw, &i.Registrations) != nil {
				fail(w, 500, "Could not load invitations")
				return
			}
			list = append(list, i)
		}
		if rows.Err() != nil {
			fail(w, 500, "Could not load invitations")
			return
		}
		reply(w, 200, list)
		return
	}
	if r.Method == "DELETE" {
		tx, ok := a.adminTx(w, r, u)
		if !ok {
			return
		}
		defer tx.Rollback(ctx)
		tag, e := tx.Exec(ctx, `UPDATE invites SET revoked_at=now() WHERE id=$1 AND ($2='owner' OR role='user') AND revoked_at IS NULL`, r.PathValue("id"), u.Role)
		if e != nil {
			fail(w, 500, "Could not revoke invitation")
			return
		}
		if tag.RowsAffected() != 1 {
			fail(w, 404, "Unused invitation not found")
			return
		}
		if tx.Commit(ctx) != nil {
			fail(w, 500, "Could not revoke invitation")
			return
		}
		w.WriteHeader(204)
		return
	}
	var in struct {
		Role    string `json:"role"`
		Hours   *int   `json:"expires_in_hours"`
		MaxUses *int   `json:"max_uses"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.Role == "" {
		in.Role = "user"
	}
	if in.Role != "user" && in.Role != "admin" {
		fail(w, 400, "Invitation role must be user or admin")
		return
	}
	if in.Role == "admin" && u.Role != "owner" {
		fail(w, 403, "Only the owner can invite an admin")
		return
	}
	exp, ok := expiry(in.Hours)
	if !ok || in.MaxUses != nil && (*in.MaxUses < 1 || *in.MaxUses > 100) {
		fail(w, 400, "Invitation expiry must be 1–720 hours and use limit 1–100 when provided")
		return
	}
	code, e := newInviteCode()
	if e != nil {
		fail(w, 500, "Could not generate invitation")
		return
	}
	tx, ok := a.adminTx(w, r, u)
	if !ok {
		return
	}
	defer tx.Rollback(ctx)
	i := invite{ID: id(), Role: in.Role, ExpiresAt: exp, Code: code, MaxUses: in.MaxUses, Registrations: []inviteRegistration{}}
	e = tx.QueryRow(ctx, `INSERT INTO invites(id,code_hash,creator_id,role,expires_at,max_uses)
 SELECT $1,$2,$3,$4,$5,$6 WHERE (SELECT count(*) FROM invites WHERE revoked_at IS NULL AND (expires_at IS NULL OR expires_at>now()) AND (max_uses IS NULL OR uses<max_uses))<200
 RETURNING created_at`, i.ID, inviteDigest(code), u.ID, i.Role, exp, i.MaxUses).Scan(&i.CreatedAt)
	if errors.Is(e, pgx.ErrNoRows) {
		fail(w, 409, "Active invitation limit reached")
		return
	}
	if e != nil || tx.Commit(ctx) != nil {
		fail(w, 500, "Could not create invitation")
		return
	}
	reply(w, 201, i)
}

func (a *App) inviteRegistrations(w http.ResponseWriter, r *http.Request, u user) {
	target := r.PathValue("id")
	if !idValid(target) {
		fail(w, 404, "Invitation not found")
		return
	}
	offset := 0
	if raw := r.URL.Query().Get("offset"); raw != "" {
		var e error
		offset, e = strconv.Atoi(raw)
		if e != nil || offset < 0 || offset > 1_000_000 {
			fail(w, 400, "Invalid registration offset")
			return
		}
	}
	ctx := r.Context()
	var found bool
	if e := a.db.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM invites WHERE id=$1 AND ($2='owner' OR role='user'))`, target, u.Role).Scan(&found); e != nil {
		fail(w, 500, "Could not load invitation")
		return
	}
	if !found {
		fail(w, 404, "Invitation not found")
		return
	}
	rows, e := a.db.Query(ctx, `SELECT r.user_id,u.email,r.registered_at FROM invite_registrations r JOIN users u ON u.id=r.user_id WHERE r.invite_id=$1 ORDER BY r.registered_at DESC,r.user_id LIMIT 100 OFFSET $2`, target, offset)
	if e != nil {
		fail(w, 500, "Could not load registrations")
		return
	}
	defer rows.Close()
	list := []inviteRegistration{}
	for rows.Next() {
		var v inviteRegistration
		if rows.Scan(&v.UserID, &v.Email, &v.RegisteredAt) != nil {
			fail(w, 500, "Could not load registrations")
			return
		}
		list = append(list, v)
	}
	if rows.Err() != nil {
		fail(w, 500, "Could not load registrations")
		return
	}
	reply(w, 200, list)
}

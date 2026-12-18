package goloom

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

type grant struct {
	ID           string     `json:"id"`
	ProviderID   string     `json:"provider_id"`
	ProviderName string     `json:"provider_name"`
	UserID       string     `json:"user_id"`
	UserEmail    string     `json:"user_email"`
	ExpiresAt    *time.Time `json:"expires_at"`
	CreatedAt    time.Time  `json:"created_at"`
	RevokedAt    *time.Time `json:"revoked_at"`
	Active       bool       `json:"active"`
}

const activeGrantSQL = `g.revoked_at IS NULL AND (g.expires_at IS NULL OR g.expires_at>clock_timestamp()) AND g.provider_revision=p.config_revision AND o.role='owner' AND NOT o.blocked AND NOT target.blocked AND p.user_id=g.owner_id`

func providerShareable(kind, endpoint, credential string) bool {
	if kind == "alibaba" || credential == "" || strings.HasPrefix(strings.ToLower(strings.TrimSpace(credential)), "sk-sp-") {
		return false
	}
	u, e := url.Parse(endpoint)
	if e != nil {
		return false
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	return host != "coding.dashscope.aliyuncs.com" && host != "coding-intl.dashscope.aliyuncs.com"
}

func (a *App) grants(w http.ResponseWriter, r *http.Request, u user) {
	ctx := r.Context()
	if r.Method == "GET" {
		rows, e := a.db.Query(ctx, `SELECT g.id,g.provider_id,p.name,g.recipient_id,target.email,g.expires_at,g.created_at,g.revoked_at,(`+activeGrantSQL+`)
  FROM provider_grants g JOIN providers p ON p.id=g.provider_id JOIN users o ON o.id=g.owner_id JOIN users target ON target.id=g.recipient_id
  WHERE g.owner_id=$1 ORDER BY g.created_at DESC LIMIT 300`, u.ID)
		if e != nil {
			fail(w, 500, "Could not load grants")
			return
		}
		defer rows.Close()
		list := []grant{}
		for rows.Next() {
			var v grant
			if rows.Scan(&v.ID, &v.ProviderID, &v.ProviderName, &v.UserID, &v.UserEmail, &v.ExpiresAt, &v.CreatedAt, &v.RevokedAt, &v.Active) != nil {
				fail(w, 500, "Could not load grants")
				return
			}
			list = append(list, v)
		}
		if rows.Err() != nil {
			fail(w, 500, "Could not load grants")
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
		tag, e := tx.Exec(ctx, `UPDATE provider_grants SET revoked_at=now() WHERE id=$1 AND owner_id=$2 AND revoked_at IS NULL`, r.PathValue("id"), u.ID)
		if e != nil {
			fail(w, 500, "Could not revoke grant")
			return
		}
		if tag.RowsAffected() != 1 {
			fail(w, 404, "Active grant not found")
			return
		}
		if tx.Commit(ctx) != nil {
			fail(w, 500, "Could not revoke grant")
			return
		}
		w.WriteHeader(204)
		return
	}
	var in struct {
		Provider string `json:"provider_id"`
		User     string `json:"user_id"`
		Hours    *int   `json:"expires_in_hours"`
	}
	if !decode(w, r, &in) {
		return
	}
	exp, ok := expiry(in.Hours)
	if !ok || !idValid(in.Provider) || !idValid(in.User) || in.User == u.ID {
		fail(w, 400, "Choose an owned provider, another user, and expiration of 1–720 hours")
		return
	}
	tx, ok := a.adminTx(w, r, u)
	if !ok {
		return
	}
	defer tx.Rollback(ctx)
	g := grant{ID: id(), ProviderID: in.Provider, UserID: in.User, ExpiresAt: exp, Active: true}
	var revision int64
	var kind, endpoint string
	var secret []byte
	e := tx.QueryRow(ctx, `SELECT name,kind,base_url,config_revision,secret FROM providers WHERE user_id=$1 AND id=$2 FOR UPDATE`, u.ID, in.Provider).Scan(&g.ProviderName, &kind, &endpoint, &revision, &secret)
	if errors.Is(e, pgx.ErrNoRows) {
		fail(w, 404, "Owned provider not found")
		return
	}
	if e != nil {
		fail(w, 500, "Could not check provider")
		return
	}
	if url, e := a.endpoint(kind, endpoint); e != nil || url != endpoint {
		fail(w, 400, "Provider endpoint is no longer approved")
		return
	}
	key, e := a.open(u.ID, in.Provider, endpoint, secret)
	if e != nil {
		fail(w, 500, "Could not check provider credential")
		return
	}
	if !providerShareable(kind, endpoint, key) {
		fail(w, 403, "This provider only supports personal use")
		return
	}

	e = tx.QueryRow(ctx, `SELECT email FROM users WHERE id=$1 AND role<>'owner' AND NOT blocked`, in.User).Scan(&g.UserEmail)
	if errors.Is(e, pgx.ErrNoRows) {
		fail(w, 404, "Active recipient not found")
		return
	}
	if e != nil {
		fail(w, 500, "Could not check recipient")
		return
	}
	_, e = tx.Exec(ctx, `UPDATE provider_grants SET revoked_at=now() WHERE provider_id=$1 AND recipient_id=$2 AND owner_id=$3 AND revoked_at IS NULL AND (provider_revision<>$4 OR expires_at<=clock_timestamp())`, in.Provider, in.User, u.ID, revision)
	if e != nil {
		fail(w, 500, "Could not manage previous grants")
		return
	}
	e = tx.QueryRow(ctx, `INSERT INTO provider_grants(id,provider_id,provider_revision,recipient_id,owner_id,expires_at)
 SELECT $1,$2,$3,$4,$5,$6 WHERE
 NOT EXISTS(SELECT 1 FROM provider_grants WHERE provider_id=$2 AND recipient_id=$4 AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at>clock_timestamp()))
 AND (SELECT count(*) FROM provider_grants g JOIN providers p ON p.id=g.provider_id JOIN users target ON target.id=g.recipient_id JOIN users o ON o.id=g.owner_id WHERE g.owner_id=$5 AND `+activeGrantSQL+`)<200
 RETURNING created_at`, g.ID, in.Provider, revision, in.User, u.ID, exp).Scan(&g.CreatedAt)
	if errors.Is(e, pgx.ErrNoRows) {
		fail(w, 409, "Grant already active or grant limit reached")
		return
	}
	if e != nil || tx.Commit(ctx) != nil {
		fail(w, 500, "Could not create grant")
		return
	}
	reply(w, 201, g)
}

type providerAccess struct {
	owner, id, kind, endpoint, model string
	secret                           []byte
	revision                         int64
	shared                           bool
}

func (a *App) lookupProvider(ctx context.Context, u user, ref string) (providerAccess, error) {
	var p providerAccess
	e := a.db.QueryRow(ctx, `SELECT p.id,p.user_id,p.kind,p.base_url,p.model,p.secret,p.config_revision,false
 FROM providers p JOIN users me ON me.id=p.user_id JOIN sessions s ON s.user_id=me.id AND s.generation=me.session_generation
 WHERE p.id=$1 AND me.id=$2 AND s.id=$3 AND s.expires_at>clock_timestamp() AND NOT me.blocked
 UNION ALL
 SELECT p.id,p.user_id,p.kind,p.base_url,p.model,p.secret,p.config_revision,true
 FROM provider_grants g JOIN providers p ON p.id=g.provider_id JOIN users o ON o.id=g.owner_id JOIN users target ON target.id=g.recipient_id
 JOIN sessions s ON s.user_id=target.id AND s.generation=target.session_generation
 WHERE g.id=$1 AND target.id=$2 AND s.id=$3 AND s.expires_at>clock_timestamp() AND `+activeGrantSQL+` LIMIT 1`, ref, u.ID, u.sessionID).
		Scan(&p.id, &p.owner, &p.kind, &p.endpoint, &p.model, &p.secret, &p.revision, &p.shared)
	return p, e
}

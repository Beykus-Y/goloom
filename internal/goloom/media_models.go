package goloom

import (
	"encoding/json"
	"errors"
	"github.com/jackc/pgx/v5"
	"net/http"
)

func (a *App) providerModels(w http.ResponseWriter, r *http.Request, u user) {
	pid := r.PathValue("id")
	if !idValid(pid) {
		fail(w, 404, "Provider not found")
		return
	}
	if r.Method == "GET" {
		var raw []byte
		err := a.db.QueryRow(r.Context(), `SELECT COALESCE(c.models,'[]'::jsonb) FROM providers p LEFT JOIN provider_model_choices c ON c.provider_id=p.id AND c.owner_id=p.user_id WHERE p.user_id=$1 AND p.id=$2`, u.ID, pid).Scan(&raw)
		if errors.Is(err, pgx.ErrNoRows) {
			fail(w, 404, "Provider not found")
			return
		}
		if err != nil {
			fail(w, 500, "Could not load models")
			return
		}
		reply(w, 200, map[string]any{"models": json.RawMessage(raw)})
		return
	}
	var in struct {
		Models []string `json:"models"`
	}
	if !decode(w, r, &in) {
		return
	}
	if len(in.Models) > 32 {
		fail(w, 400, "Too many models (maximum 32)")
		return
	}
	models := []string{}
	seen := map[string]bool{}
	for _, m := range in.Models {
		if !modelSyntax.MatchString(m) {
			fail(w, 400, "Invalid model identifier")
			return
		}
		if !seen[m] {
			models = append(models, m)
			seen[m] = true
		}
	}
	raw, _ := json.Marshal(models)
	res, e := a.db.Exec(r.Context(), `INSERT INTO provider_model_choices(owner_id,provider_id,models) SELECT user_id,id,$3::jsonb FROM providers WHERE user_id=$1 AND id=$2 ON CONFLICT(owner_id,provider_id) DO UPDATE SET models=EXCLUDED.models`, u.ID, pid, raw)
	if e != nil {
		fail(w, 500, "Could not save models")
		return
	}
	if res.RowsAffected() != 1 {
		fail(w, 404, "Provider not found")
		return
	}
	reply(w, 200, map[string]any{"models": models})
}

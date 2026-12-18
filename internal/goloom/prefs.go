package goloom

import (
	"errors"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"
)

// A preference references an owned provider ID or an opaque grant ID, never its credentials.
// Legacy chats have SQL NULL until the user actually chooses a configuration.
type modelPreferences struct {
	Provider   string `json:"provider_id"`
	Model      string `json:"model,omitempty"`
	Pulse      string `json:"pulse_provider_id,omitempty"`
	PulseModel string `json:"pulse_model,omitempty"`
}

func (a *App) validPreferences(w http.ResponseWriter, r *http.Request, u user, p *modelPreferences) bool {
	p.Model = strings.TrimSpace(p.Model)
	p.PulseModel = strings.TrimSpace(p.PulseModel)
	if !idValid(p.Provider) || (p.Model != "" && !modelSyntax.MatchString(p.Model)) || (p.PulseModel != "" && !modelSyntax.MatchString(p.PulseModel)) || (p.Pulse == "" && p.PulseModel != "") || (p.Pulse != "" && !idValid(p.Pulse)) {
		fail(w, 400, "Некорректный провайдер или идентификатор модели")
		return false
	}
	check := func(ref string) (providerAccess, bool) {
		prov, err := a.lookupProvider(r.Context(), u, ref)
		if errors.Is(err, pgx.ErrNoRows) {
			fail(w, 404, "Провайдер недоступен")
			return prov, false
		}
		if err != nil {
			fail(w, 500, "Не удалось проверить провайдера")
			return prov, false
		}
		return prov, true
	}
	main, ok := check(p.Provider)
	if !ok {
		return false
	}
	if main.shared && p.Model != "" {
		fail(w, 400, "Модель общего провайдера задаёт владелец")
		return false
	}
	if p.Pulse != "" {
		relay, ok := check(p.Pulse)
		if !ok {
			return false
		}
		if main.kind == pulseKind || relay.kind != pulseKind || relay.shared {
			fail(w, 400, "Некорректная комбинация Pulse Relay")
			return false
		}
	}
	return true
}
func (a *App) saveChatPreferences(w http.ResponseWriter, r *http.Request, u user) {
	c, ok := a.ownsChat(w, r, u)
	if !ok {
		return
	}
	var p modelPreferences
	if !decode(w, r, &p) || !a.validPreferences(w, r, u, &p) {
		return
	}
	tag, err := a.db.Exec(r.Context(), `UPDATE chats SET model_preferences=$3::jsonb WHERE id=$1 AND user_id=$2`, c, u.ID, p)
	if err != nil {
		fail(w, 500, "Не удалось сохранить модель чата")
		return
	}
	if tag.RowsAffected() != 1 {
		fail(w, 404, "Чат не найден")
		return
	}
	w.WriteHeader(204)
}

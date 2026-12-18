package goloom

import (
	"context"
	"net/http"
	"time"
)

// All fields are suitable for the authenticated chat UI and model. Never forward a
// host path, response body, token, or transport error from the broker.
type sandboxAvailability struct {
	State  string `json:"state"`
	Ready  bool   `json:"ready"`
	Detail string `json:"detail"`
}

func (a *App) checkSandbox(ctx context.Context) sandboxAvailability {
	if a.sandbox == nil {
		return sandboxAvailability{"disabled", false, "Bash и Python выключены: подключите изолированный брокер (docs/SANDBOX.md). Новый чат не нужен."}
	}
	probe, cancel := context.WithTimeout(ctx, 1200*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(probe, http.MethodGet, "http://sandbox/ready", nil)
	req.Header.Set("Authorization", "Bearer "+a.cfg.sandboxToken)
	res, e := a.sandbox.Do(req)
	if e != nil {
		return sandboxAvailability{"unreachable", false, "Брокер песочницы недоступен. Проверьте запуск и доступ к Unix-сокету."}
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusForbidden || res.StatusCode == http.StatusUnauthorized {
		return sandboxAvailability{"credentials_mismatch", false, "Брокер отклонил авторизацию. Проверьте, что приложение и брокер используют один токен."}
	}
	if res.StatusCode != http.StatusNoContent || res.Header.Get("X-GoLoom-Sandbox") != "offline-v1" {
		return sandboxAvailability{"incompatible", false, "Брокер не подтвердил готовность. Обновите брокер и проверьте его журнал запуска."}
	}
	return sandboxAvailability{"ready", true, "Bash и Python доступны в изолированной песочнице. Режим подтверждения и доступ к зависимостям задаются отдельно для каждого чата."}
}
func (a *App) sandboxStatusHTTP(w http.ResponseWriter, r *http.Request, _ user) {
	w.Header().Set("Cache-Control", "no-store")
	reply(w, http.StatusOK, a.checkSandbox(r.Context()))
}
func (s sandboxAvailability) filterTools(v []toolSpec) []toolSpec {
	if s.Ready {
		return v
	}
	out := make([]toolSpec, 0, len(v))
	for _, t := range v {
		n := t.Function.Name
		if n != "sandbox_exec" && n != "bash_exec" && n != "python_exec" {
			out = append(out, t)
		}
	}
	return out
}

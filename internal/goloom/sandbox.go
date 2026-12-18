package goloom

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"time"
)

func sandboxClient(socket string) *http.Client {
	t := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "unix", socket)
	}, MaxIdleConns: 2, MaxConnsPerHost: 2, IdleConnTimeout: 15 * time.Second, ResponseHeaderTimeout: 115 * time.Second}
	return &http.Client{Transport: t, Timeout: 120 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

type sandboxRequest struct {
	Tool   string `json:"tool"`
	Source string `json:"source"`
}
type sandboxResult struct {
	Stdout    string `json:"stdout"`
	ExitCode  int    `json:"exit_code"`
	Truncated bool   `json:"truncated"`
}

func validateSandboxConfig(c Config) error {
	if c.sandboxSocket == "" && c.sandboxToken == "" {
		return nil
	}
	if !filepath.IsAbs(c.sandboxSocket) || len(c.sandboxToken) < 32 || len(c.sandboxToken) > 256 || strings.ContainsAny(c.sandboxToken, "\x00\r\n\t ") {
		return errors.New("Sandbox requires an absolute GOLOOM_SANDBOX_SOCKET and a separate GOLOOM_SANDBOX_TOKEN (32–256 printable characters)")
	}
	return nil
}
func (a *App) sandboxRun(w http.ResponseWriter, r *http.Request, u user) {
	chat, ok := a.ownsChat(w, r, u)
	if !ok {
		return
	}
	if a.sandbox == nil {
		fail(w, 503, "Sandbox is not configured")
		return
	}
	var input sandboxRequest
	if !decode(w, r, &input) {
		return
	}
	if input.Tool != "python_exec" && input.Tool != "bash_exec" || len(input.Source) == 0 || len(input.Source) > 32<<10 {
		fail(w, 400, "Invalid sandbox tool or script")
		return
	}
	if _, loaded := a.chatRuns.LoadOrStore(chat, true); loaded {
		fail(w, 409, "Chat has a request in progress")
		return
	}
	defer a.chatRuns.Delete(chat)
	var e error
	unlock := a.lockWorkspace(chat)
	defer unlock()
	e = a.workspace.MkdirAll(u.ID+"/"+chat, 0700)

	if e != nil {
		fail(w, 500, "Could not initialize workspace")
		return
	}
	payload, _ := json.Marshal(struct {
		UserID string `json:"user_id"`
		ChatID string `json:"chat_id"`
		sandboxRequest
	}{u.ID, chat, input})
	request, e := http.NewRequestWithContext(r.Context(), "POST", "http://sandbox/run", bytes.NewReader(payload))
	if e != nil {
		fail(w, 500, "Could not create sandbox request")
		return
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+a.cfg.sandboxToken)
	res, e := a.sandbox.Do(request)
	if e != nil {
		fail(w, 502, "Sandbox is unavailable")
		return
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		switch res.StatusCode {
		case 429, 503:
			fail(w, res.StatusCode, "Sandbox is busy or unavailable")
		default:
			fail(w, 502, "Sandbox could not run script")
		}
		return
	}
	var out sandboxResult
	d := json.NewDecoder(io.LimitReader(res.Body, (256<<10)+1))
	if d.Decode(&out) != nil || d.Decode(&struct{}{}) != io.EOF || len(out.Stdout) > 128<<10 {
		fail(w, 502, "Invalid sandbox response")
		return
	}
	reply(w, 200, out)
}

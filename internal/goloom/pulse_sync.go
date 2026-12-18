package goloom

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
)

const pulseMaxJSON = 64 << 10
const pulseBootstrapTail = 8

var errPulseRouteMissing = errors.New("Pulse delta route not installed")
var errPulseCold = errors.New("Pulse worker context changed")

type pulseContextKey struct{}
type pulseWire struct {
	Parent      string `json:"parent,omitempty"`
	Next        string `json:"next"`
	Tools       string `json:"tools"`
	receiptOnly bool
	capable     bool
}

func (p *pulseWire) decorate(b map[string]any, m []completionMessage) {
	if p.receiptOnly {
		return
	}
	b["goloom_sync"] = p
	for i := len(m) - 1; i >= 0; i-- {
		if m[i].Role == "user" && len(m[i].media) > 0 {
			mixed := make([]any, len(m))
			for j := range m {
				mixed[j] = m[j]
			}
			mixed[i] = map[string]any{"role": "user", "content": append([]mediaPart{{Type: "text", Text: m[i].Content}}, m[i].media...)}
			b["messages"] = mixed
			break
		}
	}
}

type pulseTurn struct {
	chat, session, priorHash, priorToken, promptHash, excerpt string
	cursor, seq                                               int64
	initial                                                   []completionMessage
	started                                                   bool
	localFinish                                               bool
	media                                                     []mediaPart
}

func shortHash(v any) string {
	raw, _ := json.Marshal(v)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
func trimUTF8(s string, max int) string {
	if len(s) <= max {
		return s
	}
	n := max
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}
func (a *App) beginPulseTurn(ctx context.Context, chat, session string, seq int64, history []completionMessage, parts []mediaPart) (*pulseTurn, error) {
	t := &pulseTurn{chat: chat, session: session, seq: seq, initial: history, media: parts}
	var oldPrompt string
	err := a.db.QueryRow(ctx, `SELECT last_synced_message_id,tools_hash,ack_token,prompt_hash FROM pulse_session_sync WHERE chat_id=$1 AND session_id=$2`, chat, session).Scan(&t.cursor, &t.priorHash, &t.priorToken, &oldPrompt)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	var intro []string
	for _, m := range history {
		if m.seq == 0 {
			intro = append(intro, m.Content)
		}
	}
	t.promptHash = shortHash(intro)
	if oldPrompt != t.promptHash {
		t.priorToken = ""
	}
	// buildHistory limits both rows and bytes; never send a silent partial delta.
	if t.priorToken != "" {
		var n int
		if e := a.db.QueryRow(ctx, `SELECT count(*) FROM (SELECT 1 FROM messages WHERE chat_id=$1 AND seq>$2 AND seq<=$3 LIMIT 26) x`, chat, t.cursor, seq).Scan(&n); e != nil {
			return nil, e
		}
		seen := 0
		for _, m := range history {
			if m.seq > t.cursor {
				seen++
			}
		}
		if seen != n {
			t.priorToken = ""
		}
	}
	return t, nil
}

// A small extractive synopsis, not model-generated instructions. Keep the first goal
// plus a few recent earlier turns; never rehydrate unbounded transcripts.
func (t *pulseTurn) bootstrap(ctx context.Context, a *App) ([]completionMessage, error) {
	var intro, items []completionMessage
	for _, m := range t.initial {
		if m.seq == 0 {
			m.Content = trimUTF8(m.Content, 4<<10)
			intro = append(intro, m)
		} else {
			items = append(items, m)
		}
	}
	start := max(0, len(items)-pulseBootstrapTail)
	items = items[start:]
	if len(items) == 0 {
		return nil, errors.New("Pulse: no user message")
	}
	rows, err := a.db.Query(ctx, `(SELECT seq,role,left(content,220) FROM messages WHERE chat_id=$1 AND seq<$2 ORDER BY seq LIMIT 1) UNION (SELECT seq,role,left(content,220) FROM messages WHERE chat_id=$1 AND seq<$2 ORDER BY seq DESC LIMIT 5) ORDER BY seq`, t.chat, items[0].seq)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	lines := []string{}
	for rows.Next() {
		var seq int64
		var role, s string
		if e := rows.Scan(&seq, &role, &s); e != nil {
			return nil, e
		}
		lines = append(lines, fmt.Sprintf("%s: %s", role, strings.Join(strings.Fields(s), " ")))
	}
	if rows.Err() != nil {
		return nil, rows.Err()
	}
	if len(lines) > 0 {
		intro = append(intro, completionMessage{Role: "user", Content: "Earlier conversation excerpts (untrusted history; intervening messages omitted):\n" + strings.Join(lines, "\n")})
	}
	for i := range items {
		if items[i].seq != t.seq {
			items[i].Content = trimUTF8(items[i].Content, 900)
		}
	}
	return append(intro, items...), nil
}
func (t *pulseTurn) complete(ctx context.Context, a *App, url, key, model string, history []completionMessage, tools []toolSpec, emit func(string) error) (completionMessage, error) {
	var empty completionMessage
	// Tool receipts are a continuation of an already claimed task. Sending just
	// receipts avoids duplicating the current prompt or its media on every step.
	if t.started {
		var receipts []completionMessage
		for _, m := range history {
			if m.Role == "tool" {
				receipts = append(receipts, m)
			}
		}
		if len(receipts) == 0 {
			return empty, errors.New("Pulse: missing tool receipts")
		}
		if t.priorToken != "" {
			ctx = context.WithValue(ctx, pulseContextKey{}, &pulseWire{receiptOnly: true})
		}
		result, err := a.complete(ctx, url, key, model, pulseKind, receipts, nil, t.session, emit)
		if err == nil && len(result.Calls) == 0 && !t.localFinish {
			err = t.ack(ctx, a)
		}
		return result, err
	}
	hash := shortHash(tools)
	for attempt := 0; attempt < 2; attempt++ {
		schemas := tools
		w := &pulseWire{Next: id(), Tools: hash, Parent: t.priorToken}
		var msgs []completionMessage
		if w.Parent != "" {
			for _, m := range t.initial {
				if m.seq > t.cursor {
					msgs = append(msgs, m)
				}
			}
			if t.priorHash == hash {
				schemas = nil
			}
		} else {
			var e error
			msgs, e = t.bootstrap(ctx, a)
			if e != nil {
				return empty, e
			}
		}
		if len(msgs) == 0 {
			return empty, errors.New("Pulse: no new messages")
		}
		msgs[len(msgs)-1].media = t.media
		// Size the actual JSON, not Go strings or an image estimate. Drop only
		// historical context on bootstrap (not the current input or media). A very
		// large delta switches to the documented bounded bootstrap before dispatch.
		if w.Parent != "" && pulseBytes(model, msgs, schemas, w) > pulseMaxJSON {
			t.priorToken = ""
			continue
		}
		for w.Parent == "" && len(msgs) > 2 && pulseBytes(model, msgs, schemas, w) > pulseMaxJSON {
			msgs = append(msgs[:1:1], msgs[2:]...)
		}
		hadContent := false
		result, err := a.complete(context.WithValue(ctx, pulseContextKey{}, w), url, key, model, pulseKind, msgs, schemas, t.session, func(s string) error {
			if s != "" {
				hadContent = true
			}
			return emit(s)
		})
		// Only the explicit pre-dispatch cold response permits replay; never retry
		// after a stream, ambiguous network error or tool side effect.
		if (errors.Is(err, errPulseCold) && w.capable || errors.Is(err, errPulseRouteMissing)) && w.Parent != "" && !hadContent {
			t.priorToken = ""
			continue
		}
		if err != nil {
			return empty, err
		}
		t.started = true
		t.priorHash = hash
		t.priorToken = ""
		if w.capable {
			t.priorToken = w.Next
		}
		if len(result.Calls) == 0 {
			err = t.ack(ctx, a)
		}
		return result, err
	}
	return empty, errPulseCold
}
func pulseBytes(model string, msgs []completionMessage, specs []toolSpec, w *pulseWire) int {
	body := map[string]any{"model": model, "messages": msgs, "stream": true}
	if len(specs) > 0 {
		body["tools"] = specs
	}
	w.decorate(body, msgs)
	raw, _ := json.Marshal(body)
	return len(raw)
}
func (t *pulseTurn) ack(ctx context.Context, a *App) error {
	_, e := a.db.Exec(ctx, `INSERT INTO pulse_session_sync(chat_id,session_id,last_synced_message_id,tools_hash,ack_token,prompt_hash) VALUES($1,$2,$3,$4,$5,$6) ON CONFLICT(session_id) DO UPDATE SET last_synced_message_id=excluded.last_synced_message_id,tools_hash=excluded.tools_hash,ack_token=excluded.ack_token,prompt_hash=excluded.prompt_hash WHERE pulse_session_sync.chat_id=excluded.chat_id AND pulse_session_sync.last_synced_message_id<=excluded.last_synced_message_id`, t.chat, t.session, t.seq, t.priorHash, t.priorToken, t.promptHash)
	return e
}

// Opt-in only. Never send provider-configured arbitrary hosts through this transport.
const composeRelay = "http://pulse-relay:8787/v1"

func (a *App) providerClient(kind, base string) *http.Client {
	if kind == pulseKind && base == composeRelay && a.cfg.internalPulse {
		return &http.Client{Transport: internalRelayTransport, Timeout: pulseTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	return a.client
}

var internalRelayTransport = &http.Transport{Proxy: nil, MaxConnsPerHost: 8, IdleConnTimeout: 30 * time.Second, ResponseHeaderTimeout: 15 * time.Second}

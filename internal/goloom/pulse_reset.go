package goloom

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
)

const pulseGenerationSchema = `ALTER TABLE chats ADD COLUMN IF NOT EXISTS pulse_generation bigint NOT NULL DEFAULT 0`

// Legacy streaming requests do not create a durable chat_run. A short-lived,
// chat-local lease also protects these requests from a reset on a second replica.
// A dead instance cannot leave a permanent lock; no extra connection is held during streaming.
const legacyLeaseSchema = `CREATE TABLE IF NOT EXISTS chat_stream_leases(chat_id text PRIMARY KEY REFERENCES chats(id) ON DELETE CASCADE, request_id text NOT NULL, expires_at timestamptz NOT NULL)`

func chatRunGuard(ctx context.Context, tx pgx.Tx, uid, chat string) (int64, bool, error) {
	var generation int64
	err := tx.QueryRow(ctx, `SELECT pulse_generation FROM chats WHERE user_id=$1 AND id=$2 FOR UPDATE`, uid, chat).Scan(&generation)
	if err != nil {
		return 0, false, err
	}
	// A separate statement after acquiring the chat lock observes any concurrently committed lease.
	var busy bool
	err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM chat_runs WHERE chat_id=$1 AND status='running' AND lease_until>clock_timestamp()) OR EXISTS(SELECT 1 FROM chat_stream_leases WHERE chat_id=$1 AND expires_at>clock_timestamp())`, chat).Scan(&busy)
	return generation, busy, err
}

func (a *App) releaseChatStream(chat, req string) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, _ = a.db.Exec(ctx, `DELETE FROM chat_stream_leases WHERE chat_id=$1 AND request_id=$2`, chat, req)
}

func (a *App) resetChatPulse(w http.ResponseWriter, r *http.Request, u user) {
	chat, ok := a.ownsChat(w, r, u)
	if !ok {
		return
	}
	var body struct {
		Confirm bool `json:"confirm"`
	}
	if !decode(w, r, &body) {
		return
	}
	if !body.Confirm {
		fail(w, 400, "Требуется подтверждение сброса сессии Pulse")
		return
	}
	if _, busy := a.chatRuns.LoadOrStore(chat, true); busy {
		fail(w, 409, "В чате ещё выполняется задача")
		return
	}
	defer a.chatRuns.Delete(chat)
	ctx := r.Context()
	tx, err := a.db.Begin(ctx)
	if err != nil {
		fail(w, 500, "Не удалось начать сброс")
		return
	}
	defer tx.Rollback(context.Background())
	_, busy, err := chatRunGuard(ctx, tx, u.ID, chat)
	if errors.Is(err, pgx.ErrNoRows) {
		fail(w, 404, "Чат не найден")
		return
	}
	if err != nil {
		fail(w, 500, "Не удалось проверить состояние чата")
		return
	}
	if busy {
		fail(w, 409, "В чате ещё выполняется задача")
		return
	}
	if _, err = tx.Exec(ctx, `UPDATE chats SET pulse_generation=pulse_generation+1 WHERE id=$1 AND user_id=$2`, chat, u.ID); err == nil {
		_, err = tx.Exec(ctx, `DELETE FROM pulse_session_sync WHERE chat_id=$1`, chat)
	}
	if err != nil || tx.Commit(ctx) != nil {
		fail(w, 500, "Не удалось сбросить сессию Pulse")
		return
	}
	w.WriteHeader(204)
}

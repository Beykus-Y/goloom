package goloom

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/jackc/pgx/v5"
	"net/http"
	"strconv"
	"sync"
	"time"
)

var runSchema = []string{
	`CREATE TABLE IF NOT EXISTS pulse_session_sync (session_id text PRIMARY KEY,chat_id text NOT NULL REFERENCES chats(id) ON DELETE CASCADE,last_synced_message_id bigint NOT NULL,tools_hash text NOT NULL,ack_token text NOT NULL,prompt_hash text NOT NULL)`,
	`CREATE TABLE IF NOT EXISTS chat_runs (id text PRIMARY KEY,chat_id text NOT NULL REFERENCES chats(id) ON DELETE CASCADE, status text NOT NULL CHECK(status IN ('running','done','failed','cancelled')), model text NOT NULL, created_at timestamptz NOT NULL DEFAULT clock_timestamp(), lease_until timestamptz NOT NULL DEFAULT clock_timestamp()+interval '30 seconds')`,
	`CREATE UNIQUE INDEX IF NOT EXISTS chat_run_active ON chat_runs(chat_id) WHERE status='running'`,
	`CREATE INDEX IF NOT EXISTS chat_run_latest ON chat_runs(chat_id,created_at DESC)`,
	`CREATE TABLE IF NOT EXISTS chat_run_events (seq bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,run_id text NOT NULL REFERENCES chat_runs(id) ON DELETE CASCADE,name text NOT NULL,data jsonb NOT NULL)`,
	`CREATE INDEX IF NOT EXISTS chat_run_event_page ON chat_run_events(run_id,seq)`,
}
var errRunLimit = errors.New("active run limit")

type runInfo struct {
	ID     string `json:"id"`
	Chat   string `json:"chat_id"`
	Status string `json:"status"`
	Model  string `json:"model"`
}
type runEventRow struct {
	Seq  int64           `json:"seq"`
	Name string          `json:"name"`
	Data json.RawMessage `json:"data"`
}

func (a *App) registerRuns(m *http.ServeMux) {
	m.Handle("POST /api/chats/{chat}/runs", a.auth(a.stream))
	m.Handle("GET /api/chats/{chat}/runs/latest", a.auth(a.readRun))
	m.Handle("GET /api/chats/{chat}/runs/{id}/events", a.auth(a.readRun))
	m.Handle("DELETE /api/chats/{chat}/runs/{id}", a.auth(a.cancelRun))
}

// Expire orphaned leases, including after a process crash. Never replay a run:
// commands may already have side effects. One deployment may run multiple instances.
func (a *App) reserveRun(ctx context.Context, tx pgx.Tx, uid string, run runInfo) error {
	if _, e := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,261106))`, uid); e != nil {
		return e
	}
	if _, e := tx.Exec(ctx, `UPDATE chat_runs SET status='failed' WHERE status='running' AND lease_until < clock_timestamp() AND chat_id IN (SELECT id FROM chats WHERE user_id=$1)`, uid); e != nil {
		return e
	}
	// Retain the newest 20 terminal journals per chat, at most seven days.
	if _, e := tx.Exec(ctx, `DELETE FROM chat_runs WHERE chat_id=$1 AND status<>'running' AND (created_at<clock_timestamp()-interval '7 days' OR id IN (SELECT id FROM chat_runs WHERE chat_id=$1 AND status<>'running' ORDER BY created_at DESC OFFSET 20))`, run.Chat); e != nil {
		return e
	}
	var active int
	if e := tx.QueryRow(ctx, `SELECT count(*) FROM chat_runs r JOIN chats c ON c.id=r.chat_id WHERE c.user_id=$1 AND r.status='running'`, uid).Scan(&active); e != nil {
		return e
	}
	if active >= a.cfg.pulseSlots {
		return errRunLimit
	}
	_, e := tx.Exec(ctx, `INSERT INTO chat_runs(id,chat_id,status,model) SELECT $1,id,'running',$3 FROM chats WHERE id=$2 AND user_id=$4`, run.ID, run.Chat, run.Model, uid)
	return e
}
func (a *App) executeRun(ctx context.Context, run runInfo, fn func(streamEvent) (string, error)) {
	defer func() {
		if recover() != nil {
			a.endRun(run.ID, "failed", "Ошибка выполнения задачи")
		}
	}()
	child, stop := context.WithCancel(ctx)
	defer stop()
	beatDone := make(chan struct{})
	go func() {
		defer close(beatDone)
		t := time.NewTicker(5 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-child.Done():
				return
			case <-t.C:
				beat, done := context.WithTimeout(child, 4*time.Second)
				tag, e := a.db.Exec(beat, `UPDATE chat_runs SET lease_until=clock_timestamp()+interval '30 seconds' WHERE id=$1 AND status='running'`, run.ID)
				done()
				if e != nil || tag.RowsAffected() != 1 {
					if cancel, ok := a.liveRuns.Load(run.ID); ok {
						cancel.(context.CancelFunc)()
					}
					return
				}
			}
		}
	}()
	count, size := 0, 0
	event := streamEvent{mu: &sync.Mutex{}, record: func(name string, v json.RawMessage) error {
		if name == "ping" {
			return nil
		}
		count++
		size += len(v)
		if count > 8192 || size > 1<<20 {
			return errors.New("Превышен лимит журнала задачи")
		}
		tag, e := a.db.Exec(ctx, `INSERT INTO chat_run_events(run_id,name,data) SELECT id,$2,$3 FROM chat_runs WHERE id=$1 AND status='running'`, run.ID, name, []byte(v))
		if e != nil || tag.RowsAffected() != 1 {
			return errors.New("Не удалось сохранить событие задачи")
		}
		return nil
	}}
	_, e := fn(event)
	stop()
	<-beatDone
	if e != nil {
		status := "failed"
		msg := e.Error()
		if errors.Is(ctx.Err(), context.Canceled) {
			status = "cancelled"
			msg = "Задача остановлена"
		}
		a.endRun(run.ID, status, msg)
		return
	}
	a.endRun(run.ID, "done", "")
}
func (a *App) endRun(run, status, reason string) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	raw := []byte("{}")
	name := "done"
	if reason != "" {
		name = "error"
		raw, _ = json.Marshal(map[string]string{"error": reason})
	}
	_, _ = a.db.Exec(ctx, `WITH ended AS (UPDATE chat_runs SET status=$2 WHERE id=$1 AND status='running' RETURNING id) INSERT INTO chat_run_events(run_id,name,data) SELECT id,$3,$4 FROM ended`, run, status, name, raw)
}

const visibleRunStatus = `CASE WHEN r.status='running' AND r.lease_until<clock_timestamp() THEN 'failed' ELSE r.status END`

func (a *App) readRun(w http.ResponseWriter, r *http.Request, u user) {
	chat, ok := a.ownsChat(w, r, u)
	if !ok {
		return
	}
	rid := r.PathValue("id")
	var rec runInfo
	if rid != "" && !idValid(rid) {
		fail(w, 404, "Задача не найдена")
		return
	}
	err := a.db.QueryRow(r.Context(), `SELECT r.id,r.chat_id,`+visibleRunStatus+`,r.model FROM chat_runs r JOIN chats c ON c.id=r.chat_id WHERE r.chat_id=$1 AND c.user_id=$2 AND ($3='' OR r.id=$3) ORDER BY r.created_at DESC LIMIT 1`, chat, u.ID, rid).Scan(&rec.ID, &rec.Chat, &rec.Status, &rec.Model)
	if errors.Is(err, pgx.ErrNoRows) {
		if rid == "" {
			reply(w, 200, nil)
		} else {
			fail(w, 404, "Задача не найдена")
		}
		return
	}
	if err != nil {
		fail(w, 500, "Не удалось получить задачу")
		return
	}
	if rid == "" {
		reply(w, 200, rec)
		return
	}
	var after int64
	if raw := r.URL.Query().Get("after"); raw != "" {
		n, e := strconv.ParseInt(raw, 10, 64)
		if e != nil || n < 0 {
			fail(w, 400, "Некорректный курсор")
			return
		}
		after = n
	}
	rows, e := a.db.Query(r.Context(), `SELECT seq,name,data FROM chat_run_events WHERE run_id=$1 AND seq>$2 ORDER BY seq LIMIT 65`, rid, after)
	if e != nil {
		fail(w, 500, "Не удалось загрузить журнал")
		return
	}
	defer rows.Close()
	events := make([]runEventRow, 0)
	more := false
	for rows.Next() {
		if len(events) == 64 {
			more = true
			break
		}
		var ev runEventRow
		if rows.Scan(&ev.Seq, &ev.Name, &ev.Data) != nil {
			fail(w, 500, "Не удалось загрузить журнал")
			return
		}
		events = append(events, ev)
	}
	if rows.Err() != nil {
		fail(w, 500, "Не удалось загрузить журнал")
		return
	}
	reply(w, 200, map[string]any{"run": rec, "events": events, "more": more})
}
func (a *App) cancelRun(w http.ResponseWriter, r *http.Request, u user) {
	chat, ok := a.ownsChat(w, r, u)
	if !ok {
		return
	}
	rid := r.PathValue("id")
	if !idValid(rid) {
		fail(w, 404, "Задача не найдена")
		return
	}
	tag, e := a.db.Exec(r.Context(), `WITH ended AS (UPDATE chat_runs SET status='cancelled' WHERE id=$1 AND chat_id=$2 AND status='running' RETURNING id) INSERT INTO chat_run_events(run_id,name,data) SELECT id,'error','{"error":"Задача отменена"}'::jsonb FROM ended`, rid, chat)
	if e != nil {
		fail(w, 500, "Не удалось отменить задачу")
		return
	}
	if tag.RowsAffected() != 1 {
		fail(w, 404, "Активная задача не найдена")
		return
	}
	if cancel, ok := a.liveRuns.Load(rid); ok {
		cancel.(context.CancelFunc)()
	}
	w.WriteHeader(204)
}

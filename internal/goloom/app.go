package goloom

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/mail"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

type Config struct {
	Origin                      string
	internalPulse               bool
	pulseSlots                  int
	toolCallLimit               int // zero means no turn-wide call-count cap
	insecure                    bool
	registration                bool
	encKey, sessionKey          []byte
	work, web, skills           string
	webHosts                    map[string]bool
	sandboxSocket, sandboxToken string
	sandboxArtifacts            map[string]sandboxArtifact
	gitRepos                    map[string]bool
	ownerEmail, alibabaURL      string
}

func LoadConfig() (Config, error) {
	c := Config{Origin: os.Getenv("PUBLIC_ORIGIN"), insecure: os.Getenv("INSECURE_LOCAL_COOKIE") == "true", registration: os.Getenv("ALLOW_REGISTRATION") == "true", work: "workspaces", web: "web/dist", skills: "skills", webHosts: hosts(os.Getenv("WEB_FETCH_HOSTS"))}
	c.internalPulse = os.Getenv("GOLOOM_INTERNAL_PULSE") == "true"
	c.pulseSlots = 6
	if v := os.Getenv("GOLOOM_MAX_ACTIVE_RUNS"); v != "" {
		n, e := strconv.Atoi(v)
		if e != nil || n < 1 || n > 6 {
			return c, errors.New("GOLOOM_MAX_ACTIVE_RUNS must be 1..6")
		}
		c.pulseSlots = n
	}
	if v := os.Getenv("GOLOOM_TOOL_CALL_LIMIT"); v != "" {
		n, e := strconv.Atoi(v)
		if e != nil || n < 0 || n > 512 {
			return c, errors.New("GOLOOM_TOOL_CALL_LIMIT must be 0..512")
		}
		c.toolCallLimit = n
	}
	c.ownerEmail = strings.ToLower(strings.TrimSpace(os.Getenv("GOLOOM_OWNER_EMAIL")))
	if c.ownerEmail != "" {
		if addr, e := mail.ParseAddress(c.ownerEmail); e != nil || addr.Address != c.ownerEmail || len(c.ownerEmail) > 254 {
			return c, errors.New("GOLOOM_OWNER_EMAIL must be one exact email address")
		}
	}
	c.alibabaURL = strings.TrimSpace(os.Getenv("ALIBABA_TOKEN_PLAN_BASE_URL"))
	if c.alibabaURL != "" {
		if _, e := (&App{cfg: c}).endpoint("alibaba", ""); e != nil {
			return c, fmt.Errorf("ALIBABA_TOKEN_PLAN_BASE_URL: %w", e)
		}
	}
	c.gitRepos = gitRepos(os.Getenv("GOLOOM_GITHUB_REPOS"))
	artifacts, artifactErr := parseSandboxArtifacts(os.Getenv("GOLOOM_SANDBOX_ARTIFACTS"))
	if artifactErr != nil {
		return c, artifactErr
	}
	c.sandboxArtifacts = artifacts
	c.sandboxSocket = os.Getenv("GOLOOM_SANDBOX_SOCKET")
	c.sandboxToken = os.Getenv("GOLOOM_SANDBOX_TOKEN")
	if err := validateSandboxConfig(c); err != nil {
		return c, err
	}
	u, err := url.Parse(c.Origin)
	if err != nil || u.Host == "" || u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.User != nil || (u.Scheme != "https" && !(c.insecure && u.Scheme == "http" && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1"))) {
		return c, errors.New("PUBLIC_ORIGIN must be an exact HTTPS origin (without trailing slash); HTTP is local development only")
	}
	if c.insecure && u.Scheme != "http" {
		return c, errors.New("INSECURE_LOCAL_COOKIE is only for local HTTP")
	}
	for k, dst := range map[string]*[]byte{"ENCRYPTION_KEY": &c.encKey, "SESSION_KEY": &c.sessionKey} {
		*dst, err = base64.StdEncoding.DecodeString(os.Getenv(k))
		if err != nil || len(*dst) != 32 {
			return c, fmt.Errorf("%s must be a base64-encoded 32-byte key", k)
		}
	}
	if string(c.encKey) == string(c.sessionKey) {
		return c, errors.New("session and encryption keys must differ")
	}
	return c, nil
}

func hosts(s string) map[string]bool {
	out := map[string]bool{}
	for _, h := range strings.Split(s, ",") {
		h = strings.ToLower(strings.TrimSpace(h))
		if h != "" {
			out[h] = true
		}
	}
	return out
}

type App struct {
	cfg                    Config
	db                     *pgxpool.Pool
	gcm                    cipher.AEAD
	workspace              *os.Root
	client                 *http.Client
	sandbox                *http.Client
	authSlots, streamSlots chan struct{}
	workspaceLocks         [256]sync.Mutex
	chatRuns               sync.Map
	liveRuns               sync.Map
	runCtx                 context.Context
	stopRuns               context.CancelFunc
	runMu                  sync.Mutex
	runWG                  sync.WaitGroup
	sandboxApprovals       sync.Map
	artifactCache          sync.Map // verified immutable data; at most 16 operator-configured objects per process
	limiter                authLimiter
}

func New(ctx context.Context, c Config, db *pgxpool.Pool) (*App, error) {
	block, err := aes.NewCipher(c.encKey)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	if err = os.MkdirAll(c.work, 0700); err != nil {
		return nil, err
	}
	workspace, err := os.OpenRoot(c.work)
	if err != nil {
		return nil, err
	}
	a := &App{cfg: c, db: db, gcm: gcm, workspace: workspace, client: newPublicClient(), authSlots: make(chan struct{}, 4), streamSlots: make(chan struct{}, 8)}
	if c.pulseSlots == 0 {
		a.cfg.pulseSlots = 6
	}
	a.streamSlots = make(chan struct{}, a.cfg.pulseSlots)
	a.runCtx, a.stopRuns = context.WithCancel(context.Background())
	if c.sandboxSocket != "" {
		a.sandbox = sandboxClient(c.sandboxSocket)
	}
	if err = a.migrate(ctx); err != nil {
		a.stopRuns()
		workspace.Close()
		log.Printf("database migration failed (%T)", err)
		if errors.Is(err, errOwnerMigration) {
			return nil, err
		}
		return nil, errors.New("database migration failed")
	}
	return a, nil
}
func (a *App) lockWorkspace(chat string) func() {
	var n uint8
	for i := 0; i < len(chat); i++ {
		n = n*31 + chat[i]
	}
	lock := &a.workspaceLocks[n]
	lock.Lock()
	return lock.Unlock
}
func (a *App) Close() error {
	a.runMu.Lock()
	if a.stopRuns != nil {
		a.stopRuns()
	}
	a.runMu.Unlock()
	a.runWG.Wait()
	return a.workspace.Close()
}
func (a *App) migrate(ctx context.Context) error {
	tx, err := a.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	statements := []string{
		`SELECT pg_advisory_xact_lock(42107481)`,
		`CREATE TABLE IF NOT EXISTS users (id text PRIMARY KEY, email text UNIQUE NOT NULL, password_hash bytea NOT NULL, instructions text NOT NULL DEFAULT '')`,
		`CREATE TABLE IF NOT EXISTS sessions (id text PRIMARY KEY, user_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE, expires_at timestamptz NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS chats (id text PRIMARY KEY, user_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE, title text NOT NULL, created_at timestamptz NOT NULL DEFAULT now())`,
		`ALTER TABLE chats ADD COLUMN IF NOT EXISTS model_preferences jsonb`,
		`CREATE INDEX IF NOT EXISTS chats_owner ON chats (user_id,created_at)`,
		`CREATE TABLE IF NOT EXISTS messages (seq bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, id text UNIQUE NOT NULL, chat_id text NOT NULL REFERENCES chats(id) ON DELETE CASCADE, role text NOT NULL CHECK (role IN ('user','assistant')), content text NOT NULL, created_at timestamptz NOT NULL DEFAULT now())`,
		`CREATE INDEX IF NOT EXISTS messages_chat ON messages (chat_id,seq)`,
		`ALTER TABLE messages ADD COLUMN IF NOT EXISTS assistant_files jsonb NOT NULL DEFAULT '[]'`,
		`CREATE TABLE IF NOT EXISTS providers (id text PRIMARY KEY, user_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE, name text NOT NULL, kind text NOT NULL, base_url text NOT NULL, model text NOT NULL, secret bytea NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS provider_model_choices (owner_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE, provider_id text NOT NULL REFERENCES providers(id) ON DELETE CASCADE, models jsonb NOT NULL DEFAULT '[]', PRIMARY KEY(owner_id,provider_id))`,
		`CREATE TABLE IF NOT EXISTS git_profiles (user_id text PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE, author_name text NOT NULL DEFAULT '', author_email text NOT NULL DEFAULT '', secret bytea)`,
		`CREATE TABLE IF NOT EXISTS repo_clones (chat_id text PRIMARY KEY REFERENCES chats(id) ON DELETE CASCADE, user_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE, repo text NOT NULL, ref text NOT NULL, commit_sha text NOT NULL, digest text NOT NULL, files integer NOT NULL CHECK(files BETWEEN 1 AND 3000), expanded integer NOT NULL CHECK(expanded BETWEEN 0 AND 20971520), archive bytea NOT NULL CHECK(octet_length(archive)<=8388608))`,
		`CREATE INDEX IF NOT EXISTS repo_clones_owner ON repo_clones(user_id)`,
		`CREATE TABLE IF NOT EXISTS git_workspaces (chat_id text PRIMARY KEY REFERENCES chats(id) ON DELETE CASCADE, user_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE, repo text NOT NULL, branch text NOT NULL, head text NOT NULL, manifest jsonb NOT NULL)`,
		`ALTER TABLE git_workspaces ADD COLUMN IF NOT EXISTS isolated boolean NOT NULL DEFAULT false`,
		`ALTER TABLE git_workspaces ADD COLUMN IF NOT EXISTS workflow_mode text NOT NULL DEFAULT '', ADD COLUMN IF NOT EXISTS workflow_base text NOT NULL DEFAULT '', ADD COLUMN IF NOT EXISTS workflow_branches text[] NOT NULL DEFAULT '{}', ADD COLUMN IF NOT EXISTS workflow_pending text NOT NULL DEFAULT ''`,
		`ALTER TABLE git_workspaces ADD COLUMN IF NOT EXISTS workflow_auto_issues boolean NOT NULL DEFAULT false, ADD COLUMN IF NOT EXISTS issue_draft jsonb`,
		`CREATE TABLE IF NOT EXISTS git_source_edits(chat_id text NOT NULL REFERENCES git_workspaces(chat_id) ON DELETE CASCADE,path text NOT NULL,base_blob text NOT NULL,body bytea NOT NULL CHECK(octet_length(body)<=262144),PRIMARY KEY(chat_id,path))`,
		`CREATE TABLE IF NOT EXISTS memories (id text PRIMARY KEY, user_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE, content text NOT NULL, created_at timestamptz NOT NULL DEFAULT now())`,
	}
	statements = append(statements, `ALTER TABLE chats ADD COLUMN IF NOT EXISTS sandbox_preferences jsonb NOT NULL DEFAULT '{"approval":"confirm","network":"offline","artifacts":[]}'::jsonb, ADD COLUMN IF NOT EXISTS sandbox_pref_revision bigint NOT NULL DEFAULT 0, ADD COLUMN IF NOT EXISTS sandbox_artifact_pins jsonb NOT NULL DEFAULT '{}'::jsonb`)
	statements = append(statements, runSchema...)
	statements = append(statements, pulseGenerationSchema, legacyLeaseSchema)
	for _, s := range statements {
		if _, err = tx.Exec(ctx, s); err != nil {
			return err
		}
	}
	if err := a.migrateAccess(ctx, tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (a *App) Handler() http.Handler {
	m := http.NewServeMux()
	a.registerRuns(m)
	a.registerAdmin(m)
	a.registerUpdater(m)
	m.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if a.db.Ping(ctx) != nil {
			fail(w, 503, "Database is not ready")
			return
		}
		io.WriteString(w, "ok\n")
	})
	m.HandleFunc("POST /api/auth/register", a.register)
	m.HandleFunc("POST /api/auth/login", a.login)
	m.Handle("POST /api/auth/logout", a.auth(a.logout))
	m.Handle("GET /api/git/settings", a.auth(a.gitSettings))
	m.Handle("PUT /api/git/settings", a.auth(a.gitSettings))
	m.Handle("POST /api/chats/{chat}/git/clone", a.auth(a.repoCloneHTTP))
	m.Handle("DELETE /api/chats/{chat}/git/clone", a.auth(a.repoCloneHTTP))
	m.Handle("POST /api/chats/{chat}/git/import", a.auth(a.gitImport))
	for _, method := range []string{"GET", "PUT", "POST"} {
		m.Handle(method+" /api/chats/{chat}/git/workflow", a.auth(a.gitWorkflowHTTP))
	}
	m.Handle("GET /api/chats/{chat}/git/status", a.auth(a.gitStatus))
	m.Handle("GET /api/chats/{chat}/git/diff", a.auth(a.gitDiff))
	m.Handle("POST /api/chats/{chat}/git/push", a.auth(a.gitPush))
	m.Handle("GET /api/chats/{chat}/sandbox/preferences", a.auth(a.sandboxPrefsHTTP))
	m.Handle("PUT /api/chats/{chat}/sandbox/preferences", a.auth(a.sandboxPrefsHTTP))
	m.Handle("GET /api/sandbox/status", a.auth(a.sandboxStatusHTTP))
	m.Handle("POST /api/chats/{chat}/sandbox", a.auth(a.sandboxRun))
	m.Handle("POST /api/chats/{chat}/sandbox-approval/{id}", a.auth(a.sandboxApprove))
	m.Handle("POST /api/chats/{chat}/web-fetch", a.auth(a.fetchPage))
	m.Handle("GET /api/skills", a.auth(a.skillsHTTP))
	m.Handle("GET /api/skills/{name}", a.auth(a.skillsHTTP))
	m.Handle("GET /api/me", a.auth(func(w http.ResponseWriter, r *http.Request, u user) { reply(w, 200, u) }))
	m.Handle("GET /api/chats", a.auth(a.chats))
	m.Handle("POST /api/chats", a.auth(a.createChat))
	m.Handle("DELETE /api/chats/{chat}", a.auth(a.deleteChat))
	m.Handle("POST /api/chats/{chat}/pulse/reset", a.auth(a.resetChatPulse))
	m.Handle("PUT /api/chats/{chat}/preferences", a.auth(a.saveChatPreferences))
	m.Handle("GET /api/chats/{chat}/messages", a.auth(a.messages))
	m.Handle("POST /api/chats/{chat}/messages", a.auth(a.stream))
	m.Handle("GET /api/providers", a.auth(a.providers))
	m.Handle("GET /api/providers/{id}/models", a.auth(a.providerModels))
	m.Handle("PUT /api/providers/{id}/models", a.auth(a.providerModels))
	m.Handle("POST /api/providers", a.auth(a.saveProvider))
	m.Handle("GET /api/providers/{id}/pulse", a.auth(a.pulseControl))
	m.Handle("POST /api/providers/{id}/pulse/replenish", a.auth(a.pulseControl))
	m.Handle("PUT /api/providers/{id}", a.auth(a.saveProvider))
	m.Handle("DELETE /api/providers/{id}", a.auth(a.deleteProvider))
	m.Handle("GET /api/settings", a.auth(a.settings))
	m.Handle("PUT /api/settings", a.auth(a.settings))
	m.Handle("GET /api/memory", a.auth(a.memory))
	m.Handle("POST /api/memory", a.auth(a.memory))
	m.Handle("DELETE /api/memory/{id}", a.auth(a.memory))
	m.Handle("GET /api/chats/{chat}/files", a.auth(a.files))
	m.Handle("POST /api/chats/{chat}/files", a.auth(a.upload))
	m.Handle("GET /api/chats/{chat}/files/{name}", a.auth(a.download))
	m.Handle("GET /api/chats/{chat}/preview/{name}", a.auth(a.mediaPreview))
	m.HandleFunc("GET /api/", func(w http.ResponseWriter, r *http.Request) { fail(w, 404, "Not found") })
	m.Handle("GET /", spaHandler(a.cfg.web))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; font-src 'self'; img-src 'self' data:; connect-src 'self'; object-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		if !a.cfg.insecure {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		if strings.HasPrefix(r.URL.Path, "/api/") {
			h.Set("Cache-Control", "no-store")
			switch r.Method {
			case "GET", "HEAD", "OPTIONS":
			default:
				if r.Header.Get("Origin") != a.cfg.Origin || r.Header.Get("X-GoLoom") != "1" {
					fail(w, 403, "Invalid request origin")
					return
				}
			}
		}
		m.ServeHTTP(w, r)
	})
}

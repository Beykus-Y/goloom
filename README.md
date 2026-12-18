# GoLoom

GoLoom is a self-hosted web chat for OpenAI-compatible models. Chats, settings, memories and provider credentials live in PostgreSQL. Uploaded files and files produced by tools stay in a per-chat workspace. The chat streams replies and tool progress over SSE.

## What runs now

- Email/password accounts (bcrypt), signed HttpOnly cookies, session revocation and same-origin mutation protection. Disable signups after creating accounts.
- Per-account provider settings for DeepSeek, OpenRouter, Alibaba Coding Plan (international endpoint) and operator-allowlisted OpenAI-compatible HTTPS endpoint. Credentials are write-only through the API and encrypted with AES-256-GCM in the database.
- Chats, model selection, streaming and a bounded (at most eight tool calls per turn) workspace tool loop. Text file listing, reading and creation, read-only memory tool, and two built-in, text-only skills. Memory and instructions are editable in the UI.
- Upload and download files up to 20 MiB per file; up to 50 files and 100 MiB per chat. Tools see only the selected chat. Submitted text, selected prior messages, settings, relevant stored facts and tool results are sent to the configured model endpoint when you run a turn. Only use trusted providers; do not put sensitive data into prompts or tool-accessible files that cannot be sent to that provider.
- Optional explicit public web fetch (operator allowlist; no redirects or ambient credentials) and optional offline Python/Bash runner through a separate host broker. These actions must be initiated by the authenticated user; model replies cannot invoke arbitrary commands. The runner is off by default. See [API](docs/API.md) and [sandbox setup](docs/SANDBOX.md).
- Optional GitHub workspace integration imports a bounded snapshot of top-level regular files from operator-allowlisted public repositories, shows local changes and small text diffs, and appends a commit only after explicit user confirmation and an atomic expected-head check. This is not a full Git clone: no nested directories, history, file deletions, private repositories or autonomous push. A fine-grained PAT is encrypted and never passed to the model or offline sandbox. No live provider account is required for the local test fixture.

## Deploy on an Ubuntu VPS

Use a dedicated non-root deploy account, Docker Compose v2 and a TLS reverse proxy. Keep Docker access with the deploy account; the web service must not mount the Docker socket. Keep PostgreSQL private. Run the application on a single VPS instance in this MVP.

```bash
git clone https://github.com/Beykus-Y/goloom.git
cd goloom
umask 077
cp .env.example .env
openssl rand -base64 32 # use the value for SESSION_KEY
openssl rand -base64 32 # generate a DIFFERENT value for ENCRYPTION_KEY
openssl rand -hex 32    # use for POSTGRES_PASSWORD
# Edit .env: set keys and PUBLIC_ORIGIN=https://your-domain.
# Set ALLOW_REGISTRATION=true briefly to create the first authorized account.
docker compose up -d --build
curl -fsS http://127.0.0.1:8080/healthz
```

Configure the HTTPS reverse proxy to forward requests to `http://127.0.0.1:8080`. Keep response buffering off for SSE and give streamed responses at least 125 seconds before timing out. Open the public origin once routing and TLS are configured, create your account, then switch `ALLOW_REGISTRATION=false` and apply it with `docker compose up -d goloom`. For purely local development only, use `PUBLIC_ORIGIN=http://localhost:8080` and `INSECURE_LOCAL_COOKIE=true`.

PostgreSQL tables are initialized during server startup; the HTTP health check returns 200 only while the database responds. Back up the DB, workspace data and encryption key separately. Changing `ENCRYPTION_KEY` without re-encrypting existing credentials makes them unreadable. Rotating `SESSION_KEY` signs users out. Restrict outbound access if needed. Set `GOLOOM_GITHUB_REPOS` to explicitly enable owned public GitHub repositories. Set `CUSTOM_PROVIDER_HOSTS` or `WEB_FETCH_HOSTS` to an explicit comma-separated hostname allowlist only if you intend to use those features; HTTPS public addresses only. A reverse proxy should also rate-limit authentication and enforce the desired connection/body limits. Keep other occupants out of the deploy checkout and workspace storage.

## Automatic updates and rollback

After the first successful deployment, optionally schedule `scripts/update.sh` under the **same deploy account** via cron or a systemd user timer. Start it in the dedicated `main` checkout. It locks against overlapping runs, checks that the checkout is clean, fetches `origin/main`, and does nothing when unchanged. It tags the exact running image as `goloom:prev`, fast-forwards to the fetched head, rebuilds GoLoom locally, rebuilds the sandbox image only when files under `sandbox/` changed, and checks `/healthz` for up to 15 seconds. On failure it restores the prior checkout and image, starts the previous service and checks health again. Set the same `COMPOSE_FILE` for the updater as for initial deployment if using optional Compose overrides.

Rollback is not a database restore. Keep backups before updating; future schema changes must remain backward compatible or require a deliberate operator-managed migration. This script never pushes or publishes a container image.

## Build and test

```bash
go test ./...
go build ./...
(cd web && npm ci && npm run build)
```

The optional integration suite uses a **disposable** PostgreSQL database and a local fake provider. Set `GOLOOM_POSTGRES_TEST=1` with `PGHOST`, `PGPORT`, `PGUSER`, `PGDATABASE`, `PGPASSWORD` and local fixture `PGSSLMODE`, then rerun `go test ./...`. It creates and removes an isolated test schema. Production provider keys are neither needed nor sent anywhere in the tests.

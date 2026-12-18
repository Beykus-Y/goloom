# GoLoom

GoLoom is a self-hosted web chat for OpenAI-compatible models. Chats, settings, memories and provider credentials live in PostgreSQL. Uploaded files and files produced by tools stay in a per-chat workspace. The chat streams replies and tool progress over SSE.

## What runs now

- Email/password accounts (bcrypt), signed HttpOnly cookies, session revocation and same-origin mutation protection. The first registration is the owner. After bootstrap, disable public signups and issue expiring or count-limited invitations instead. Owners manage admins and provider grants; admins manage regular users and invitations.
- Per-account provider settings for DeepSeek, OpenRouter, Alibaba Cloud Model Studio Token Plan (Singapore, `sk-sp-…`) and custom OpenAI- or Anthropic-compatible public HTTP(S) endpoints. Credentials are write-only through the API and encrypted with AES-256-GCM in the database.
- [Pulse Relay and ChatGPT Dots](docs/PULSE.md) as a direct provider or an optional worker pool for DeepSeek and other tool-calling models. GoLoom handles delegation, follow-ups and progress. A connected Dot starts workers through MCP Events.
- Chats, model selection, streaming and a bounded (at most eight tool calls per turn) workspace tool loop. Text file listing, reading and creation, read-only memory tool, and a [skill catalog with guides and runnable workspace, Git and sandbox actions](docs/SKILLS.md) visible in Settings → Навыки. Memory and instructions are editable in the UI.
- Upload and download files up to 20 MiB per file; up to 50 files and 100 MiB per chat. Tools see only the selected chat. Submitted text, selected prior messages, settings, relevant stored facts and tool results are sent to the configured model endpoint when you run a turn. Only use trusted providers; do not put sensitive data into prompts or tool-accessible files that cannot be sent to that provider.
- Optional explicit public web fetch (operator allowlist; no redirects or ambient credentials) and optional offline Python/Bash runner through a separate host broker. The chat defaults to confirmation for each exact script; its owner can opt into automatic runs per chat. The worker has no network interface for outbound requests. Operators can configure optional public, digest-pinned dependency inputs; no open proxy or credentials are provided. The runner is off by default. See [API](docs/API.md) and [sandbox setup](docs/SANDBOX.md).
- GitHub workspace integration opens public repositories anonymously without an allowlist or token. It imports a bounded top-level snapshot, browses nested source on demand, and can inspect recent history and CI at its pinned commit. A separately enabled write uses an encrypted fine-grained PAT, explicit user confirmation of the reviewed diff and an atomic expected-head check. No private repositories, remote deletes or automatic pushes are supported. The offline sandbox can initialize Git over its selected files with `goloom-git-init`; that temporary branch is not a clone and has no upstream history or credentials.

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
GOLOOM_BUILD_COMMIT="$(git rev-parse HEAD)" docker compose up -d --build
# Use the actual host port from GOLOOM_PORT if it differs from 8080.
curl -fsS http://127.0.0.1:8080/healthz
```

The host-side port is `GOLOOM_PORT` (default `8080`); the service stays bound to loopback. Configure the HTTPS reverse proxy to forward requests to `http://127.0.0.1:8080` or to your configured port. Keep response buffering off for SSE and give streamed responses at least 125 seconds before timing out. Open the public origin once routing and TLS are configured, create your account, then switch `ALLOW_REGISTRATION=false` and apply it with `docker compose up -d goloom`. For purely local development only, use `PUBLIC_ORIGIN=http://localhost:8080` and `INSECURE_LOCAL_COOKIE=true`.

PostgreSQL tables are initialized during server startup; the HTTP health check returns 200 only while the database responds. Back up the DB, workspace data and encryption key separately. Changing `ENCRYPTION_KEY` without re-encrypting existing credentials makes them unreadable. Rotating `SESSION_KEY` signs users out. Restrict outbound access if needed. Leave `GOLOOM_GITHUB_REPOS` empty for anonymous public read-only use. Set it only to list public repositories where signed-in users may explicitly publish reviewed changes with their own authorized PAT. The `WEB_FETCH_HOSTS` allowlist applies only to explicit web imports. A reverse proxy should also rate-limit authentication and enforce the desired connection/body limits. Keep other occupants out of the deploy checkout and workspace storage.

## Accounts, invites and provider access

On a fresh database, start registration only as long as needed for the owner to sign up; restrict exposure until that first account exists. Existing deployments should set `GOLOOM_OWNER_EMAIL` to the known first account before upgrading. This explicitly selects the owner even if the old database cannot reconstruct account creation order. Do not expose registration on an uninitialized public endpoint.

Custom provider URLs accept public domains and public IPv4/IPv6 addresses, including explicit ports, for all accounts. No host list or environment switch is needed. GoLoom checks every resolved address before dialing and rejects local, private, link-local and other non-public destinations. Redirects are disabled. Use HTTPS. Plain HTTP exposes the API key and message contents on the network.

The built-in Alibaba provider uses `https://coding-intl.dashscope.aliyuncs.com/v1` unless the operator sets `ALIBABA_TOKEN_PLAN_BASE_URL`. For Singapore Token Plan set it to `https://token-plan.ap-southeast-1.maas.aliyuncs.com/compatible-mode/v1`. After changing the endpoint, edit the provider and re-enter the matching key. Existing saved keys stay bound to the previous endpoint. Token Plan and Coding Plan are not interchangeable. Check [Alibaba's plan terms and endpoints](https://www.alibabacloud.com/help/en/model-studio/base-url). Alibaba and Pulse Relay providers cannot be granted to other accounts. A granted provider can consume the owner's quota, so grant only to trusted users.

## One-command deployment refresh

Run this once in your **existing** dedicated deployment checkout after upgrading to a version that includes `run.sh`:

```bash
git pull --ff-only origin main && ./run.sh
```

Later, just run `./run.sh`. It fast-forwards `main`, rebuilds the app and installed optional services, then starts them. Docker build cache is retained. The managed sandbox refreshes its pinned worker and broker using the already configured rootless daemon; a local Relay with `.env.pulse` is rebuilt too. The script reuses the existing Compose project, env files and overlays, so database, workspace and Relay volumes are not removed. An external Relay is left alone. It never installs services, resets Git or regenerates credentials. If your Compose version does not record extra dotenv paths, set `GOLOOM_RUN_EXTRA_ENV_FILES=/path/first.env:/path/second.env`. For the legacy host-managed sandbox layout, keep using [the dedicated setup](docs/SANDBOX.md).

## Automatic updates and rollback

After the first successful deployment, optionally schedule `scripts/update.sh` under the **same deploy account** via cron or a systemd user timer. Start it in the dedicated `main` checkout. It locks against overlapping runs, checks that the checkout is clean, fetches `origin/main`, and does nothing when unchanged. It tags the exact running image as `goloom:prev`, fast-forwards to the fetched head, rebuilds GoLoom locally, rebuilds the sandbox image only when files under `sandbox/` changed, and checks `/healthz` for up to 15 seconds. On failure it restores the prior checkout and image, starts the previous service and checks health again. Set the same `COMPOSE_FILE` for the updater as for initial deployment if using optional Compose overrides.

To enable **Админка → Автообновление** on an existing VPS, run the following from the dedicated deploy checkout as the same non-root account that can already run Docker Compose and fetch Git:

```bash
./scripts/install-updater.sh
export COMPOSE_FILE=docker-compose.yml:compose.updater.yml
GOLOOM_BUILD_COMMIT="$(git rev-parse HEAD)" docker compose up -d --build
```

The installer creates and enables a **systemd user timer**; it does not edit `.env` or install system services. For the optional sandbox, set `GOLOOM_UPDATER_COMPOSE_FILE=docker-compose.yml:compose.sandbox.yml:compose.updater.yml` for the installer and use that same `COMPOSE_FILE` for every Compose command. Make sure the user service can reach your Docker context. To keep it running after logout, enable systemd lingering for that deploy user through your normal VPS admin process. One installation per deploy user is supported by the supplied unit names.

The application can only enqueue fixed marker names; it does not see Docker, host Git, shell arguments or environment secrets. The host writes a separate read-only status log for the UI. Owners and admins can request a version check; only the owner can apply an update. For detailed errors, run `journalctl --user -u goloom-updater.service` on the host. Uninstall by disabling the timer (`systemctl --user disable --now goloom-updater.timer`) and removing the updater Compose override from future launches.

Rollback is not a database restore. Keep backups before updating; future schema changes must remain backward compatible or require a deliberate operator-managed migration. This script never pushes or publishes a container image.

## Build and test

```bash
go test ./...
go build ./...
(cd web && npm ci && npm test && npm run build)
./scripts/tests/updater.sh # real local Git; mock Docker and HTTP health
```

The optional integration suite uses a **disposable** PostgreSQL database and a local fake provider. Set `GOLOOM_POSTGRES_TEST=1` with `PGHOST`, `PGPORT`, `PGUSER`, `PGDATABASE`, `PGPASSWORD` and local fixture `PGSSLMODE`, then rerun `go test ./...`. It creates and removes an isolated test schema. Production provider keys are neither needed nor sent anywhere in the tests.

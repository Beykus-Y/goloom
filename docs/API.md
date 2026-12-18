# GoLoom HTTP API

All browser traffic is same-origin. Mutations require the matching Origin and `X-GoLoom: 1`; use JSON except file uploads (multipart field `file`). Errors use `{"error":"..." }`. The session is never exposed to JavaScript.

- POST /api/auth/register: `{email,password,invite_code?}` → `{id,email,role}`. A valid invite allows signup even if public registration is disabled. Login takes `{email,password}` and returns the same account data.
- POST /api/auth/logout: 204
- GET /api/me: `{id,email,role}`; 401 if not authenticated.
- GET /api/chats: array of `{id,title}`; POST sends `{title}`; DELETE /api/chats/{id} removes chat.
- GET /api/chats/{id}/messages: array of `{id,role,content,created_at}`.
- POST /api/chats/{id}/messages: `{content,provider_id,model}` → SSE `delta` with `{content}`, `status` with `{name,state}`, `done` with `{}`, or `error` with `{error}`. When sandbox tools are enabled, `sandbox_approval` carries `{id,tool,source,expires_in_seconds}`. In per-chat automatic mode, `sandbox_auto` records the exact source, selected network mode and artifact IDs without waiting. POST `/api/chats/{id}/sandbox-approval/{approval}` with `{approve:true|false}` answers once from the same chat and browser session. `sandbox_result` reports state, separate stdout/stderr, exit code and published files; `workspace_files` reports artifacts from other tools. Persisted assistant messages include file metadata, not execution logs.
- GET /api/providers: array of `{id,name,kind,base_url,model,has_key}`; POST creates with `{name,kind,base_url,model,api_key}`. PUT/DELETE /api/providers/{id}; omit key on PUT to retain it. Keys are never returned.
- GET /api/memory: array of `{id,content}`; POST with `{content}`; DELETE /api/memory/{id}.
- GET and PUT /api/settings: `{instructions}`.
- GET /api/chats/{id}/files: array of `{name,size}`. POST uploads; GET /api/chats/{id}/files/{name} downloads.
- GET/PUT /api/chats/{id}/sandbox/preferences: full replacement `{approval:"confirm"|"auto",network:"offline"|"artifacts",artifacts:[id,...]}`, strictly owner-only. Both return current values, `network_available`, `available_artifacts:[{id,filename,sha256}]` and `needs_reselection`. Default: confirm, offline, empty selection. PUT refuses unknown IDs, raw URLs and selecting dependencies when unconfigured. Selecting a mode changes neither GitHub permissions nor Docker isolation.
- POST /api/chats/{id}/sandbox: explicit user action; JSON `{tool:"python_exec"|"bash_exec",source}`, returns `{stdout,exit_code,truncated}`. An operator-configured local broker is required; otherwise 503. It is not callable by the model.
- POST /api/chats/{id}/web-fetch: explicit user action with JSON `{url,name}`, where `name` is a new `.md` file. Saves the untrusted extracted content into the current workspace. Disabled unless the VPS operator configures `WEB_FETCH_HOSTS` (comma-separated public HTTPS hostnames). No authentication or redirects are forwarded; only the explicitly submitted URL is fetched.

## Pulse Relay

Add a private provider with `kind: "pulse_relay"`, a public relay origin or its `/v1` base, the relay API key and a model such as `gpt-6.2-astra-ultra`. See [setup and testing](PULSE.md).

- `GET /api/providers/{id}/pulse` returns `{models,subscriptions?,warm?,active_sessions?}`. A successful catalog request does not guarantee a connected worker. The counts come from the relay as a whole.
- `POST /api/providers/{id}/pulse/replenish` with `{"confirm":true}` asks the relay to fill its configured pool. Returns `{requested}`, the number of new requests, which may be zero. Both routes require an owned Pulse provider.
- `POST /api/chats/{id}/messages` accepts optional `pulse_provider_id` and `pulse_model` alongside the primary provider. With a relay selected, the coordinator can call `pulse_delegate` with string arguments `agent` and `task`. Omitting the worker model uses the relay provider's saved model. Selecting Pulse as the primary provider starts a direct chat and excludes delegation.
- Pulse turns additionally emit SSE `ping` with `{}` every 15 seconds and delegated calls emit `pulse` with `{id,agent,model,state}`. States are `running`, `done` and `failed`. Failures include a sanitized `error`. Only the coordinator receives worker results. Session identifiers and provider credentials are server-controlled.

## Administration

- GET /api/version → `{version,commit}`. The running commit is stamped at build time; unversioned builds report `unknown`.
- GET /api/admin/users lists accounts. PATCH /api/admin/users/{id} sets `blocked` or `role`, and POST /api/admin/users/{id}/reset-sessions invalidates all existing sessions without resetting the password. Admins can manage regular accounts; only the owner can assign roles or manage admins. The single owner cannot be blocked or demoted through this API.
- GET/POST /api/admin/invites lists or creates invites; DELETE /api/admin/invites/{id} revokes one. Raw codes are returned only at creation; the list identifies registration history without exposing reusable codes.
- GET/POST /api/admin/grants lists or creates access to an owned provider. DELETE /api/admin/grants/{id} stops future requests with that grant. Guests select the grant's provider entry in chat and use its configured model, not the underlying writable provider ID. In-flight upstream requests cannot be recalled. Alibaba and Pulse Relay grants are not supported.
- GET /api/admin/update returns read-only status. POST /api/admin/update/check queues a check; POST /api/admin/update/apply queues an update (owner only). Accepted jobs return 202. Responses include `{enabled,current_commit,remote_commit,update_available,state,log,updated_at}`. Poll the GET endpoint during queued/checking/updating. A host runner must be installed; the API does not run shell commands or receive Docker access.

## Optional GitHub integration

The operator enables specific public repositories with `GOLOOM_GITHUB_REPOS=owner/repo,owner/another`. Only the fixed GitHub API host is contacted. The model and sandbox never receive the credential or a push tool.

- GET /api/git/settings → `{enabled,has_key,author_name,author_email,allowed_repos}`. PUT accepts `{api_key?,author_name,author_email}`; absent key leaves it unchanged and an empty key deletes it. Credentials are write-only. GitHub commits use the token owner's GitHub identity; author name/email are saved local preferences, not applied as an author override.
- POST /api/chats/{id}/git/import: `{repo,branch}` imports a snapshot of up to 48 small regular top-level files (256 KiB/file, 4 MiB total) into an empty chat. No executable files, nested directories, symlinks, submodules, histories or hidden files are imported. Returns `{repo,branch,expected_head,imported,skipped}`.
- GET /api/chats/{id}/git/status → `{repo,branch,expected_head,preview_id,changes:[{name,status}]}`. Available statuses: `new`, `modified`, `protected`, `too_large`. No clone yields 404. Uploading reviewed replacements uses the normal multipart endpoint with the explicit query flag `?replace=1`.
- GET /api/chats/{id}/git/diff?name=FILE → `{diff}` for small changed text. Binary, large, protected and unchanged files are not given a textual diff.
- POST /api/chats/{id}/git/push: `{expected_head,preview_id,message,confirm:true}`. Only explicit user confirmation of the current status is accepted. Returns `{commit,warning?}`. Creates one commit only when GitHub still reports the expected head via the GraphQL mutation, respects branch rules, never rewrites history, and publishes only new/modified eligible files. No deletion. Use a fine-grained PAT restricted to the allowed repository. Always review all bytes being published. If GitHub changed, import into a fresh chat before trying again.

#!/usr/bin/env bash
# Test run.sh's real Git fast-forward and Compose command wiring without Docker.
set -Eeuo pipefail
repo=$(cd "$(dirname "$0")/../.." && pwd)
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
export GIT_AUTHOR_NAME=GoLoom GIT_AUTHOR_EMAIL=test@example.test
export GIT_COMMITTER_NAME=GoLoom GIT_COMMITTER_EMAIL=test@example.test
git init -q --bare --initial-branch=main "$tmp/origin"
git clone -q "$tmp/origin" "$tmp/source"
cp "$repo/run.sh" "$tmp/source/"
mkdir "$tmp/source/scripts" "$tmp/bin"
cat > "$tmp/source/scripts/prepare-sandbox.sh" <<'STUB'
#!/usr/bin/env bash
set -eu
[[ -S "$1" && -f remote-version ]] || exit 92
printf 'prepare %s\n' "$1" >> "$FAKE_LOG"
STUB
chmod +x "$tmp/source/scripts/prepare-sandbox.sh"
printf '.env*\n' > "$tmp/source/.gitignore"
for f in docker-compose.yml compose.sandbox-managed.yml compose.sandbox.yml compose.pulse.yml compose.pulse-client.yml; do touch "$tmp/source/$f"; done
git -C "$tmp/source" add .
git -C "$tmp/source" commit -qm base
git -C "$tmp/source" push -q origin main
git clone -q "$tmp/origin" "$tmp/deploy"
touch "$tmp/source/remote-version"
git -C "$tmp/source" add remote-version
git -C "$tmp/source" commit -qm next
git -C "$tmp/source" push -q origin main
export FAKE_ROOT="$tmp/deploy" FAKE_LOG="$tmp/commands" PATH="$tmp/bin:$PATH"
printf 'unparsed=literal\n' > "$FAKE_ROOT/.env"
cat > "$tmp/bin/docker" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
case "$1" in
  ps)
    if [[ "${FAKE_MODE:-}" == base ]]; then exit 0; fi
    if [[ "$*" == *service=pulse-relay ]]; then printf '%s\n' relay; else printf '%s\n' app; fi
    ;;
  inspect)
    case "$3" in
      *working_dir*) printf '%s\n' "$FAKE_ROOT" ;;
      *config_files*)
        if [[ "$4" == relay ]]; then
          printf '%s/compose.pulse.yml\n' "$FAKE_ROOT"
        elif [[ "$FAKE_MODE" == legacy ]]; then
          printf '%s/docker-compose.yml,%s/compose.sandbox.yml\n' "$FAKE_ROOT" "$FAKE_ROOT"
        else
          printf '%s/docker-compose.yml,%s/compose.pulse-client.yml,%s/compose.sandbox-managed.yml\n' "$FAKE_ROOT" "$FAKE_ROOT" "$FAKE_ROOT"
        fi
        ;;
      *environment_file*)
        if [[ "$4" == relay ]]; then
          printf '%s/.env.pulse\n' "$FAKE_ROOT"
        elif [[ "$FAKE_MODE" == legacy ]]; then
          printf '%s/.env\n' "$FAKE_ROOT"
        else
          printf '%s/.env,%s/.env.extra,%s/.env.sandbox-managed\n' "$FAKE_ROOT" "$FAKE_ROOT" "$FAKE_ROOT"
        fi
        ;;
      *project*) if [[ "$4" == relay ]]; then echo relay-prev; else echo my-goloom; fi ;;
      *) exit 91 ;;
    esac
    ;;
  compose)
    [[ "${2:-}" != version ]] || exit 0
    [[ -f remote-version && -n "${GOLOOM_BUILD_COMMIT:-}" ]] || exit 93
    printf '%s\n' "$*" >> "$FAKE_LOG"
    if [[ "$*" == *" port goloom 8080" ]]; then printf '%s\n' '127.0.0.1:9097'; fi
    ;;
  *) exit 94 ;;
esac
STUB
cat > "$tmp/bin/curl" <<'STUB'
#!/usr/bin/env bash
[[ "$*" == *" http://127.0.0.1:9097/healthz" ]] || exit 23
printf '200'
STUB
chmod +x "$tmp/bin/docker" "$tmp/bin/curl"
FAKE_MODE=base "$FAKE_ROOT/run.sh" >/dev/null
[[ $(git -C "$FAKE_ROOT" rev-parse HEAD) == "$(git -C "$tmp/source" rev-parse HEAD)" ]]
grep -q 'build goloom$' "$FAKE_LOG"
! grep -q 'sandbox-broker\|pulse-relay' "$FAKE_LOG"
: > "$FAKE_LOG"
touch "$FAKE_ROOT/.env.pulse" "$FAKE_ROOT/.env.extra"
if FAKE_MODE=legacy "$FAKE_ROOT/run.sh" >/dev/null 2>"$tmp/error"; then echo 'legacy layout was silently changed' >&2; exit 1; fi
grep -q 'host-managed sandbox' "$tmp/error"
[[ ! -s "$FAKE_LOG" ]]
if python3 - "$tmp/rootless.sock" <<'PY'
import os, stat, sys
try:
    os.mknod(sys.argv[1], stat.S_IFSOCK | 0o600)
except PermissionError:
    raise SystemExit(2)
PY
then
  printf 'GOLOOM_MANAGED_ROOTLESS_SOCKET=%s\n' "$tmp/rootless.sock" > "$FAKE_ROOT/.env.sandbox-managed"
  FAKE_MODE=managed "$FAKE_ROOT/run.sh" >/dev/null
  grep -q 'prepare .*rootless.sock' "$FAKE_LOG"
  grep -q -- '--env-file .*\.env\.extra.*-p my-goloom.*compose.pulse-client.yml.*build goloom sandbox-broker$' "$FAKE_LOG"
  grep -q -- '-p relay-prev.*build pulse-relay$' "$FAKE_LOG"
  grep -q -- '-p relay-prev.*up .*pulse-relay$' "$FAKE_LOG"
  grep -q -- '-p my-goloom.*up .*goloom sandbox-broker$' "$FAKE_LOG"
  ! grep -Eq '(^| )down( |$)|--volumes|reset --hard' "$FAKE_LOG"
else
  printf '%s\n' 'SKIP managed Docker socket fixture (socket inode unavailable)' >&2
fi
git -C "$FAKE_ROOT" commit --allow-empty -qm 'unpublished deployment change'
: > "$FAKE_LOG"
if FAKE_MODE=base "$FAKE_ROOT/run.sh" >/dev/null 2>"$tmp/error"; then echo 'unpublished main was deployed' >&2; exit 1; fi
grep -q 'differs from fetched origin/main' "$tmp/error"
[[ ! -s "$FAKE_LOG" ]]
echo 'GoLoom run.sh: fast-forward, installed layouts and safe Compose commands passed.'

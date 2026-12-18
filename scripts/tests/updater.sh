#!/usr/bin/env bash
# Real local Git repository and updater scripts; Docker/health are deterministic fakes.
set -Eeuo pipefail
src=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
export FIX="$tmp" GIT_AUTHOR_NAME=GoLoom GIT_AUTHOR_EMAIL=test@example.test GIT_COMMITTER_NAME=GoLoom GIT_COMMITTER_EMAIL=test@example.test
mkdir -p "$tmp/bin"
export PATH="$tmp/bin:$PATH"
git init -q -b main "$tmp/origin"
mkdir "$tmp/origin/scripts"
cp "$src/scripts/"{update,updater-daemon}.sh "$tmp/origin/scripts/"
printf '.updater-data/\n' >"$tmp/origin/.gitignore"
git -C "$tmp/origin" add .
git -C "$tmp/origin" commit -qm base
git clone -q "$tmp/origin" "$tmp/deploy"
cd "$tmp/deploy"
old=$(git rev-parse HEAD)
mkdir -p .updater-data/{requests,status}
cat >"$tmp/bin/docker" <<'MOCK'
#!/usr/bin/env bash
set -eu
printf '%s\n' "$*" >>"$FIX/docker.calls"
case "$*" in
 'compose ps -q goloom') echo container ;;
 'inspect --format {{.Image}} container') if [[ -f "$FIX/running" ]]; then cat "$FIX/running"; else echo sha256:old; fi ;;
 'image tag sha256:old goloom:prev') ;;
 'image tag goloom:prev goloom:current') printf 'sha256:old\n' >"$FIX/image" ;;
 'compose build goloom') test -n "$GOLOOM_BUILD_COMMIT"; printf 'sha256:new\n' >"$FIX/image" ;;
 'image inspect --format {{.Id}} goloom:current') cat "$FIX/image" ;;
 'compose up -d --no-deps --no-build --force-recreate goloom') cp "$FIX/image" "$FIX/running" ;;
 'compose port goloom 8080') echo 127.0.0.1:19873 ;;
 *) echo "Unexpected mock docker args: $*" >&2; exit 1 ;;
esac
MOCK
cat >"$tmp/bin/curl" <<'MOCK'
#!/usr/bin/env bash
set -eu
[[ "${*: -1}" == "http://127.0.0.1:19873/healthz" ]]
if [[ -f "$FIX/fail_new" && "$(cat "$FIX/running")" == sha256:new ]]; then printf 503; else printf 200; fi
MOCK
chmod +x "$tmp/bin/"*
# The status checker does not invoke Docker or advance HEAD.
: >.updater-data/requests/check
./scripts/updater-daemon.sh
grep -q '"state":"up_to_date"' .updater-data/status/status.log
test ! -e "$tmp/docker.calls"
echo next >"$tmp/origin/feature"
git -C "$tmp/origin" add feature
git -C "$tmp/origin" commit -qm next
next=$(git -C "$tmp/origin" rev-parse HEAD)
: >.updater-data/requests/check
./scripts/updater-daemon.sh
grep -q '"update_available":true' .updater-data/status/status.log
grep -q "\"remote_commit\":\"$next\"" .updater-data/status/status.log
test "$(git rev-parse HEAD)" = "$old"
test ! -e "$tmp/docker.calls"
# The request must not execute or consume contents of an injected link.
echo 'do not touch' >"$tmp/marker-target"
ln -s "$tmp/marker-target" .updater-data/requests/trigger
touch "$tmp/fail_new"
if ./scripts/updater-daemon.sh; then echo 'Expected simulated unhealthy update' >&2; exit 1; fi
grep -q '"state":"failed"' .updater-data/status/status.log
test "$(git rev-parse HEAD)" = "$old"
test "$(cat "$tmp/running")" = sha256:old
test "$(cat "$tmp/marker-target")" = 'do not touch'
test ! -L .updater-data/requests/trigger
rm "$tmp/fail_new"
: >.updater-data/requests/trigger
./scripts/updater-daemon.sh
grep -q '"state":"updated"' .updater-data/status/status.log
test "$(git rev-parse HEAD)" = "$next"
test "$(cat "$tmp/running")" = sha256:new
if grep -q '^build ' "$tmp/docker.calls"; then echo 'Unchanged sandbox was rebuilt' >&2; exit 1; fi
printf 'Updater status, configured loopback port, health rollback and recovery passed.\n'

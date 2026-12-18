#!/usr/bin/env bash
# Run only from a dedicated deploy checkout (rootless Docker, no uncommitted changes).
set -Eeuo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."
exec 9>.git/goloom-update.lock
flock -n 9 || exit 0
[[ -z "$(git status --porcelain --untracked-files=normal)" ]] || { echo "Refusing to update a dirty checkout" >&2; exit 1; }
[[ "$(git branch --show-current)" == main ]] || { echo "Deploy checkout must be on main" >&2; exit 1; }
git fetch origin main
old=$(git rev-parse HEAD)
new=$(git rev-parse origin/main)
[[ "$old" != "$new" ]] || exit 0
git merge-base --is-ancestor "$old" "$new" || { echo "Refusing a non-fast-forward update" >&2; exit 1; }
running=$(docker compose ps -q goloom)
[[ -n "$running" ]] || { echo "Install the initial version with docker compose up -d --build first" >&2; exit 1; }
docker image tag "$(docker inspect --format '{{.Image}}' "$running")" goloom:prev
if docker image inspect goloom-sandbox:current >/dev/null 2>&1; then
  docker image tag goloom-sandbox:current goloom-sandbox:prev
else
  docker image rm goloom-sandbox:prev >/dev/null 2>&1 || true
fi
health() {
  local end=$((SECONDS+15))
  while (( SECONDS < end )); do
    if [[ "$(curl -sS -o /dev/null -w '%{http_code}' --max-time 1 http://127.0.0.1:8080/healthz 2>/dev/null || true)" == 200 ]]; then return 0; fi
    sleep 0.25
  done
  return 1
}
rollback() {
  local status=${1:-1}
  trap - ERR
  echo "GoLoom update failed; restoring ${old}" >&2
  git reset --hard "$old" && docker image tag goloom:prev goloom:current && docker compose up -d --no-build goloom && health || echo "Rollback failed; operator intervention required" >&2
  if docker image inspect goloom-sandbox:prev >/dev/null 2>&1; then docker image tag goloom-sandbox:prev goloom-sandbox:current || true; else docker image rm goloom-sandbox:current >/dev/null 2>&1 || true; fi
  exit "$status"
}
trap 'rollback "$?"' ERR
git pull --ff-only origin main
[[ "$(git rev-parse HEAD)" == "$new" ]] || rollback 1
docker compose build goloom
if ! git diff --quiet "$old" HEAD -- sandbox/; then
  docker build -t goloom-sandbox:current sandbox/
fi
docker compose up -d --no-build goloom
health || rollback 1
echo "GoLoom updated to $(git rev-parse HEAD)"

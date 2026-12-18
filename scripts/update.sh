#!/usr/bin/env bash
# Run only from a dedicated deploy checkout (rootless Docker, no uncommitted changes).
set -Eeuo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."
mode=${1:-apply}
[[ $# -le 1 && ( "$mode" == apply || "$mode" == --check ) ]] || exit 2
exec 9>.git/goloom-update.lock
flock -n 9 || { echo "Another GoLoom update is running" >&2; exit 1; }
[[ -z "$(git status --porcelain --untracked-files=normal)" ]] || { echo "Refusing to update a dirty checkout" >&2; exit 1; }
[[ "$(git branch --show-current)" == main ]] || { echo "Deploy checkout must be on main" >&2; exit 1; }
git fetch --no-tags origin refs/heads/main:refs/remotes/origin/main
old=$(git rev-parse --verify HEAD)
new=$(git rev-parse --verify origin/main)
git merge-base --is-ancestor "$old" "$new" || { echo "Refusing a non-fast-forward update" >&2; exit 1; }
if [[ "$mode" == --check ]]; then
  printf '%s %s\n' "$old" "$new"
  exit 0
fi
[[ "$old" != "$new" ]] || exit 0
running=$(docker compose ps -q goloom)
[[ -n "$running" ]] || { echo "Install the initial version with docker compose up -d --build first" >&2; exit 1; }
previous_image=$(docker inspect --format '{{.Image}}' "$running")
docker image tag "$previous_image" goloom:prev
sandbox_changed=0
# Inputs to a sandbox build live only under sandbox/.
if ! git diff --quiet "$old" "$new" -- sandbox/; then
  sandbox_changed=1
  if docker image inspect goloom-sandbox:current >/dev/null 2>&1; then
    docker image tag goloom-sandbox:current goloom-sandbox:prev
  else
    docker image rm goloom-sandbox:prev >/dev/null 2>&1 || true
  fi
fi
health() {
  local expected=$1 cid mapping end
  cid=$(docker compose ps -q goloom) || return 1
  [[ -n "$cid" && "$(docker inspect --format '{{.Image}}' "$cid")" == "$expected" ]] || return 1
  mapping=$(docker compose port goloom 8080) || return 1
  # The standard Compose service publishes only to loopback. Get its actual
  # external port rather than assuming 8080 or sourcing a shell env file.
  [[ "$mapping" =~ ^127\.0\.0\.1:[0-9]{1,5}$ ]] || return 1
  end=$((SECONDS+15))
  while (( SECONDS < end )); do
    if [[ "$(curl --noproxy '*' -sS -o /dev/null -w '%{http_code}' --max-time 1 "http://$mapping/healthz" 2>/dev/null || true)" == 200 ]]; then return 0; fi
    sleep 0.25
  done
  return 1
}
rollback() {
  local status=${1:-1}
  trap - ERR
  trap '' TERM INT
  echo "GoLoom update failed; restoring ${old}" >&2
  local rollback_failed=0
  if (( sandbox_changed )); then
    if docker image inspect goloom-sandbox:prev >/dev/null 2>&1; then
      docker image tag goloom-sandbox:prev goloom-sandbox:current || rollback_failed=1
    else
      docker image rm goloom-sandbox:current >/dev/null 2>&1 || true
    fi
  fi
  export GOLOOM_BUILD_COMMIT="$old"
  git reset --hard "$old" && docker image tag goloom:prev goloom:current &&
    docker compose up -d --no-deps --no-build --force-recreate goloom &&
    health "$previous_image" || rollback_failed=1
  if (( rollback_failed )); then echo "Rollback failed; operator intervention required" >&2; fi
  exit "$status"
}
trap 'rollback "$?"' ERR
trap 'rollback 143' TERM
trap 'rollback 130' INT
git pull --ff-only origin main
[[ "$(git rev-parse HEAD)" == "$new" ]] || rollback 1
export GOLOOM_BUILD_COMMIT="$new"
docker compose build goloom
expected_image=$(docker image inspect --format '{{.Id}}' goloom:current)
if (( sandbox_changed )); then
  docker build -t goloom-sandbox:current sandbox/
fi
docker compose up -d --no-deps --no-build --force-recreate goloom
health "$expected_image" || rollback 1
echo "GoLoom updated to $(git rev-parse HEAD)"

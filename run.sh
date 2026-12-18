#!/usr/bin/env bash
# Update a dedicated GoLoom checkout and its installed Compose services.
set -Eeuo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")"
root=$(pwd -P)
die() { printf 'GoLoom: %s\n' "$*" >&2; exit 1; }
[[ $# == 0 ]] || die 'Usage: ./run.sh'
for command in docker git flock curl; do command -v "$command" >/dev/null || die "Missing command: $command"; done
[[ $(git branch --show-current) == main ]] || die 'Run from the dedicated main checkout.'
[[ -z $(git status --porcelain --untracked-files=normal) ]] || die 'Checkout has local changes. Commit or move them first; nothing was reset.'
exec 9>"$(git rev-parse --git-path goloom-update.lock)"
flock -n 9 || die 'Another GoLoom update is running.'
docker compose version >/dev/null

# Compose records its project name, file list and working directory on deployed
# containers. Reuse those rather than creating a parallel project/empty volumes.
app_project=''
app_files=''
app_env=''
relay_project=''
relay_files=''
relay_env=''
foreign_app=false
foreign_relay=false
discover() {
  local service=$1 ids cid dir project files env_files
  ids=$(docker ps -aq --filter "label=com.docker.compose.service=$service") || die 'Could not query the current Docker context.'
  while IFS= read -r cid; do
    [[ -n "$cid" ]] || continue
    dir=$(docker inspect -f '{{index .Config.Labels "com.docker.compose.project.working_dir"}}' "$cid") || die 'Could not inspect deployed services.'
    if [[ ! -d "$dir" || "$(cd "$dir" && pwd -P)" != "$root" ]]; then
      if [[ "$service" == goloom ]]; then foreign_app=true; else foreign_relay=true; fi
      continue
    fi
    project=$(docker inspect -f '{{index .Config.Labels "com.docker.compose.project"}}' "$cid")
    files=$(docker inspect -f '{{index .Config.Labels "com.docker.compose.project.config_files"}}' "$cid")
    env_files=$(docker inspect -f '{{index .Config.Labels "com.docker.compose.project.environment_file"}}' "$cid")
    [[ "$env_files" != "<no value>" ]] || env_files=''
    [[ "$project" =~ ^[a-z0-9][a-z0-9_-]*$ && -n "$files" ]] || die 'Existing project has invalid Compose labels.'
    if [[ "$service" == goloom ]]; then
      [[ -z "$app_project" || "$app_project" == "$project" && "$app_files" == "$files" && "$app_env" == "$env_files" ]] || die 'Multiple GoLoom deployments in this checkout; use their existing Compose commands.'
      app_project=$project; app_files=$files; app_env=$env_files
    else
      [[ -z "$relay_project" || "$relay_project" == "$project" && "$relay_files" == "$files" && "$relay_env" == "$env_files" ]] || die 'Multiple local Relay deployments; use their existing Compose commands.'
      relay_project=$project; relay_files=$files; relay_env=$env_files
    fi
  done <<< "$ids"
}
discover goloom
discover pulse-relay
[[ -n "$app_project" || "$foreign_app" == false ]] || die 'A GoLoom container was found in another checkout. Run this from that deployment directory.'
[[ ! -f .env.pulse || -n "$relay_project" || "$foreign_relay" == false ]] || die 'A Relay container was found in another checkout. Keep it external rather than replacing or duplicating it.'
[[ -z "$relay_project" || -n "$relay_env" || -f .env.pulse ]] || die 'Local Relay is missing .env.pulse. Restore its existing env file; no credentials were regenerated.'
[[ -n "$app_files" ]] || app_files="$root/docker-compose.yml"

app=(docker compose)
relay=(docker compose)
IFS=, read -r -a app_dotenv <<< "${app_env:-$root/.env}"
for f in "${app_dotenv[@]}"; do [[ -f "$f" ]] || die "Missing active GoLoom env file: $f"; app+=(--env-file "$f"); done
[[ -z "$app_project" ]] || app+=(-p "$app_project")
[[ -z "$relay_project" ]] || relay+=(-p "$relay_project")
# Deployment-specific dotenv files, if previously supplied via extra flags.
# The files are given to Compose verbatim, not sourced as shell code.
if [[ -n "${GOLOOM_RUN_EXTRA_ENV_FILES:-}" ]]; then
  IFS=: read -r -a extra_env <<< "$GOLOOM_RUN_EXTRA_ENV_FILES"
  for f in "${extra_env[@]}"; do [[ -f "$f" ]] || die "Missing extra env file: $f"; app+=(--env-file "$f"); done
fi
managed=false legacy=false pulse_client=false
IFS=, read -r -a app_config <<< "$app_files"
for f in "${app_config[@]}"; do
  [[ -f "$f" ]] || die "Missing active Compose file: $f"
  case ${f##*/} in
    compose.sandbox-managed.yml) managed=true ;;
    compose.sandbox.yml) legacy=true ;;
    compose.pulse-client.yml) pulse_client=true ;;
  esac
  app+=(-f "$f")
done
[[ "$legacy" == false ]] || die 'This installation uses a host-managed sandbox broker. Do not mix it with the managed overlay; follow docs/SANDBOX.md for that layout.'
if [[ ( -f .env.sandbox-managed || -n "${GOLOOM_RUN_ROOTLESS_SOCKET:-}" ) && "$managed" == false ]]; then
  managed=true
  app+=(-f "$root/compose.sandbox-managed.yml")
fi
if [[ "$managed" == true && ",$app_env," != *",$root/.env.sandbox-managed,"* ]]; then
  app+=(--env-file "$root/.env.sandbox-managed")
fi
local_relay=false
if [[ -f .env.pulse || -n "$relay_project" ]]; then
  local_relay=true
  IFS=, read -r -a relay_dotenv <<< "${relay_env:-$root/.env.pulse}"
  for f in "${relay_dotenv[@]}"; do [[ -f "$f" ]] || die "Missing active Relay env file: $f"; relay+=(--env-file "$f"); done
  IFS=, read -r -a relay_config <<< "${relay_files:-$root/compose.pulse.yml}"
  for f in "${relay_config[@]}"; do
    [[ -f "$f" ]] || die "Missing active Relay Compose file: $f"
    relay+=(-f "$f")
  done
fi
if [[ "$pulse_client" == true && "$local_relay" == false ]]; then
  printf '%s\n' 'Keeping the existing Relay network; external Relay will not be rebuilt.' >&2
fi
if [[ "$managed" == true ]]; then
  socket=${GOLOOM_RUN_ROOTLESS_SOCKET:-}
  if [[ -z "$socket" && -f .env.sandbox-managed ]]; then
    socket=$(sed -n 's/^GOLOOM_MANAGED_ROOTLESS_SOCKET=//p' .env.sandbox-managed)
  fi
  if [[ -z "$socket" ]] && id -u goloom-worker >/dev/null 2>&1; then
    socket="/run/user/$(id -u goloom-worker)/docker.sock"
  fi
  [[ "$socket" == /* && -S "$socket" ]] || die 'Managed sandbox is configured, but its rootless Docker socket is missing. Start that daemon and retry.'
fi

git pull --ff-only origin main
export GOLOOM_BUILD_COMMIT
GOLOOM_BUILD_COMMIT=$(git rev-parse HEAD)
[[ "$GOLOOM_BUILD_COMMIT" == "$(git rev-parse --verify FETCH_HEAD)" ]] || die 'Local main differs from fetched origin/main; nothing was rebuilt.'
export COMPOSE_PARALLEL_LIMIT=1
if [[ "$managed" == true ]]; then
  ./scripts/prepare-sandbox.sh "$socket"
fi
services=(goloom)
[[ "$managed" == false ]] || services+=(sandbox-broker)

# Build all installed images first. An image build failure leaves the existing
# services running. Use Compose's cache; never down/prune, reset or remove volumes.
"${app[@]}" build "${services[@]}"
if [[ "$local_relay" == true ]]; then
  "${relay[@]}" build pulse-relay
  "${relay[@]}" up -d --no-build --wait --wait-timeout 90 pulse-relay
fi
"${app[@]}" up -d --no-build --wait --wait-timeout 90 "${services[@]}"
"${app[@]}" ps
mapping=$("${app[@]}" port goloom 8080) || die 'GoLoom started but did not report a health-check port.'
[[ "$mapping" =~ ^127\.0\.0\.1:[0-9]{1,5}$ ]] || die 'GoLoom started with a non-standard port mapping. Check /healthz manually on the configured listener.'
end=$((SECONDS+30))
until [[ $(curl --noproxy '*' --max-time 2 -s -o /dev/null -w '%{http_code}' "http://$mapping/healthz" || true) == 200 ]]; do
  (( SECONDS < end )) || die 'GoLoom did not reach HTTP 200 on /healthz. Inspect the Compose logs; persistent volumes were not removed.'
  sleep 1
done
printf 'GoLoom %s rebuilt and started (/healthz: 200). Persistent volumes were not removed.\n' "$GOLOOM_BUILD_COMMIT"

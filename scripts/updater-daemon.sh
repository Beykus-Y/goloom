#!/usr/bin/env bash
# Host-only. An empty marker requests one hard-coded operation; no marker contents
# are ever read or passed to a shell. Status is a separate read-only app mount.
set -Eeuo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."
state=.updater-data
[[ -d "$state" && ! -L "$state" && -O "$state" &&
   -d "$state/requests" && ! -L "$state/requests" && -O "$state/requests" &&
   -d "$state/status" && ! -L "$state/status" && -O "$state/status" ]] || exit 1
exec 8>.git/goloom-updater-daemon.lock
flock -n 8 || exit 0
unset GIT_DIR GIT_WORK_TREE
if [[ -f "$state/requests/trigger" || -L "$state/requests/trigger" ]]; then
  request=trigger
elif [[ -f "$state/requests/check" || -L "$state/requests/check" ]]; then
  request=check
else
  exit 0
fi
valid_commit() {
  [[ "$1" =~ ^[0-9a-f]{40}$ ]]
}
head_commit() {
  local sha
  sha=$(git rev-parse --verify HEAD 2>/dev/null) || return 1
  valid_commit "$sha" || return 1
  printf '%s' "$sha"
}
status() {
  local phase=$1 message=$2 live=${3:-} upstream=${4:-} available=${5:-false} tmp
  [[ -z "$live" ]] || valid_commit "$live" || return 1
  [[ -z "$upstream" ]] || valid_commit "$upstream" || return 1
  tmp=$(mktemp "$state/status/.result.XXXXXX")
  printf '{"state":"%s","log":"%s","current_commit":"%s","remote_commit":"%s","update_available":%s,"updated_at":"%s"}\n' \
    "$phase" "$message" "$live" "$upstream" "$available" "$(date -u +%FT%TZ)" >"$tmp"
  chmod 0644 "$tmp"
  mv -fT -- "$tmp" "$state/status/status.log"
}
before=$(head_commit || true)
if [[ "$request" == check ]]; then
  status checking "Проверяем origin/main." "$before"
  rm -f -- "$state/requests/check"
  if output=$(./scripts/update.sh --check); then
    read -r local_sha remote_sha extra <<<"$output"
    if [[ -z "${extra:-}" ]] && valid_commit "${local_sha:-}" && valid_commit "${remote_sha:-}"; then
      if [[ "$local_sha" == "$remote_sha" ]]; then
        status up_to_date "В origin/main нет новых коммитов." "$local_sha" "$remote_sha"
      else
        status idle "В origin/main доступно обновление." "$local_sha" "$remote_sha" true
      fi
      exit 0
    fi
  fi
  status failed "Не удалось проверить origin/main. Подробности в журнале systemd." "$before"
  exit 1
fi
status updating "Собираем и проверяем GoLoom на сервере." "$before"
rm -f -- "$state/requests/trigger"
if ./scripts/update.sh; then
  after=$(head_commit)
  if [[ "$before" == "$after" ]]; then
    status up_to_date "В origin/main нет новых коммитов." "$after" "$after"
  else
    status updated "Обновлено. Проверка /healthz прошла." "$after" "$after"
  fi
else
  status failed "Обновление не удалось. Подробности отката в журнале systemd." "$(head_commit || true)"
  exit 1
fi

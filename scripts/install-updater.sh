#!/usr/bin/env bash
# Run manually as the dedicated non-root Docker / Git deploy user.
set -Eeuo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."
[[ "$(id -u)" != 0 ]] || { echo "Use the non-root GoLoom deploy account." >&2; exit 1; }
path=$(pwd -P)
[[ "$path" =~ ^/[a-zA-Z0-9._/-]+$ ]] || { echo "Install from a path without spaces or special characters." >&2; exit 1; }
[[ "$(git branch --show-current)" == main ]] || { echo "Install from the dedicated main checkout." >&2; exit 1; }
compose=${GOLOOM_UPDATER_COMPOSE_FILE:-docker-compose.yml:compose.updater.yml}
case "$compose" in
  docker-compose.yml:compose.updater.yml|docker-compose.yml:compose.sandbox.yml:compose.updater.yml|docker-compose.yml:compose.pulse-client.yml:compose.updater.yml|docker-compose.yml:compose.sandbox.yml:compose.pulse-client.yml:compose.updater.yml) ;;
  *) echo "Unsupported Compose file list. Configure custom service overrides manually." >&2; exit 1 ;;
esac
systemctl --user show-environment >/dev/null
systemctl --user stop goloom-updater.timer 2>/dev/null || true
# Parent is deploy-user-only. The empty marker spool is the sole writable
# container bind; allow the remapped rootless Docker app UID to write there.
ensure_dir() {
  local d=$1 mode=$2
  [[ ! -L "$d" ]] || return 1
  if [[ -e "$d" ]]; then [[ -d "$d" && -O "$d" ]] || return 1; else mkdir -- "$d"; fi
  chmod "$mode" "$d"
}
ensure_dir .updater-data 0700
ensure_dir .updater-data/requests 1777
ensure_dir .updater-data/status 0755
unitdir=${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user
install -d -m 0755 "$unitdir"
cat > "$unitdir/goloom-updater.service" <<UNIT
[Unit]
Description=GoLoom host updater
[Service]
Type=oneshot
WorkingDirectory=$path
Environment=COMPOSE_FILE=$compose
ExecStart=$path/scripts/updater-daemon.sh
TimeoutStartSec=20min
TimeoutStopSec=90s
KillMode=mixed
NoNewPrivileges=yes
PrivateTmp=yes
UNIT
cat > "$unitdir/goloom-updater.timer" <<'UNIT'
[Unit]
Description=Watch for GoLoom web update requests
[Timer]
OnActiveSec=3s
OnUnitInactiveSec=3s
AccuracySec=1s
[Install]
WantedBy=timers.target
UNIT
systemctl --user daemon-reload
systemctl --user enable --now goloom-updater.timer
printf 'Run the web service with this same checkout and COMPOSE_FILE=%s\n' "$compose"

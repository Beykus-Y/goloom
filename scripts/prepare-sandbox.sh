#!/usr/bin/env bash
# Prepare an explicitly selected local rootless worker daemon and a private
# env file. Never source project .env, restart the app, switch its Docker
# context, mount its socket into GoLoom, or migrate/delete any existing data.
set -euo pipefail
umask 077
cd "$(dirname "$0")/.."
usage(){ echo "Usage: scripts/prepare-sandbox.sh [/absolute/path/to/rootless/docker.sock]" >&2; exit 2; }
(( $# <= 1 )) || usage
socket=${1:-${XDG_RUNTIME_DIR:-/run/user/$(id -u)}/docker.sock}
[[ "$socket" =~ ^/[a-zA-Z0-9._/-]+$ && -S "$socket" && ! -L "$socket" ]] ||
 { echo "Pass an existing rootless Docker Unix socket. This helper does not install or start Docker." >&2; exit 1; }
file=.env.sandbox-managed
if [[ -e "$file" || -L "$file" ]]; then
 [[ -f "$file" && ! -L "$file" && -O "$file" && "$(stat -c %a "$file")" == 600 ]] ||
  { echo "Refusing to overwrite an unsafe sandbox env file." >&2; exit 1; }
 token=$(sed -n 's/^GOLOOM_MANAGED_BROKER_TOKEN=//p' "$file")
 [[ "$token" =~ ^[0-9a-f]{64}$ ]] || { echo "Invalid existing broker token; not modified." >&2; exit 1; }
else
 token=$(openssl rand -hex 32)
fi
worker=(docker --host "unix://$socket")
caps=$("${worker[@]}" info --format '{{range .SecurityOptions}}{{println .}}{{end}}')
grep -Eq '^name=rootless(,|$)' <<<"$caps" ||
 { echo "Refusing rootful Docker: a dedicated rootless worker engine is required." >&2; exit 1; }
limits=$("${worker[@]}" info --format '{{.CgroupVersion}} {{.CgroupDriver}} {{.MemoryLimit}} {{.SwapLimit}} {{.CPUCfsQuota}} {{.PidsLimit}}')
[[ "$limits" == '2 systemd true true true true' ]] ||
 { echo "The worker daemon needs delegated cgroup v2 CPU, memory, swap and PID limits." >&2; exit 1; }
# The numeric group of the socket *as seen inside the app's Compose engine*.
# For the same rootless engine, the owning user's group is normally mapped to 0.
compose_security=$(docker info --format '{{range .SecurityOptions}}{{println .}}{{end}}')
gid=$(stat -c %g -- "$socket")
if grep -Eq '^name=rootless(,|$)' <<<"$compose_security"; then
 [[ "$(docker info --format '{{.ID}}')" == "$("${worker[@]}" info --format '{{.ID}}')" && "$gid" == "$(id -g)" ]] ||
 { echo "Cannot confirm the worker socket group in this rootless Compose context." >&2; exit 1; }
 gid=0
elif grep -Eq '^name=userns(,|$)' <<<"$compose_security"; then
 echo "Custom Docker user namespace mapping: configure the host-broker deployment in docs/SANDBOX.md instead." >&2; exit 1
fi
"${worker[@]}" build --tag goloom-sandbox:current sandbox/
image=$("${worker[@]}" image inspect --format '{{.Id}}' goloom-sandbox:current)
[[ "$image" =~ ^sha256:[0-9a-f]{64}$ ]] || { echo "No verified local worker image ID." >&2; exit 1; }
tmp=$(mktemp .env.sandbox-managed.XXXXXXXX)
trap 'rm -f -- "$tmp"' EXIT
printf 'GOLOOM_MANAGED_ROOTLESS_SOCKET=%s\nGOLOOM_MANAGED_SOCKET_GID=%s\nGOLOOM_MANAGED_WORKER_ID=%s\nGOLOOM_MANAGED_BROKER_TOKEN=%s\n' "$socket" "$gid" "$image" "$token" >"$tmp"
mv -T -- "$tmp" "$file"
echo "Prepared pinned worker and private .env.sandbox-managed. No services were restarted."
echo "Keep your current Compose project, env files and overlays. Append --env-file .env.sandbox-managed -f compose.sandbox-managed.yml and run: up -d --build sandbox-broker goloom"

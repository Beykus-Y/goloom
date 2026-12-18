#!/usr/bin/env bash
# Generate a separate secret file for the optional Pulse Relay instance.
set -euo pipefail
cd "$(dirname "$0")/.."
umask 077
origin=${1:-}
if [[ $# != 1 || ! "$origin" =~ ^https://([a-z0-9]([a-z0-9-]*[a-z0-9])?\.)+[a-z]{2,63}(:([1-9][0-9]{0,4}))?$ ]]; then
  echo 'Usage: scripts/init-pulse.sh https://pulse.example.com (lowercase public domain, no trailing slash)' >&2
  exit 1
fi
port=${BASH_REMATCH[4]:-0}
if ((port == 443 || port > 65535)) || [[ "$origin" =~ \.(localhost|local)(:|$) ]]; then
  echo 'Use a public HTTPS origin. Omit the default :443 port.' >&2
  exit 1
fi
api_key=$(openssl rand -hex 32)
owner_code=$(openssl rand -hex 32)
event_key=$(openssl rand -base64 32 | tr '+/' '-_' | tr -d '=\n')
file=$(mktemp .env.pulse.XXXXXXXX)
trap 'rm -f -- "$file"' EXIT
cat > "$file" <<EOF
PULSE_PUBLIC_URL=$origin
PULSE_API_KEY=$api_key
PULSE_OWNER_CODE=$owner_code
PULSE_EVENT_KEY=$event_key
PULSE_PORT=18799
PULSE_WARM_POOL_SIZE=1
PULSE_WARM_POOL_MODEL=gpt-6.2-astra
PULSE_WARM_POOL_EFFORT=ultra
# PULSE_WARM_POOL_TARGETS=gpt-6.2-astra:ultra:1,gpt-6.2-sol:high:1
EOF
# Link atomically without replacing credentials for an existing volume.
ln -T "$file" .env.pulse
echo 'Created .env.pulse (0600). Keep it private and follow docs/PULSE.md.'

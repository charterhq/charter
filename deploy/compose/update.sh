#!/bin/sh
# Replaces the core behind the proxy without a pause: the new one starts next to the old one, takes the work, and
# then the old one ends what it has begun and leaves.
#   CHARTER_IMAGE=<new image> ./update.sh
set -eu
cd "$(dirname "$0")"
compose() { docker compose -f charter.yml -f proxy.yml "$@"; }

old=$(compose ps -q agentd)
if [ -z "$old" ]; then
  compose up -d --wait
  exit
fi
n=$(printf '%s\n' "$old" | wc -l)
if ! compose up -d --no-deps --no-recreate --scale agentd=$((n * 2)) --wait agentd; then
  echo "the new core is not ready, the old one goes on:" >&2
  for c in $(compose ps -aq agentd); do
    case "$old" in *"$c"*) ;; *) docker logs --tail 20 "$c" >&2; docker rm -f "$c" >/dev/null ;; esac
  done
  exit 1
fi
for c in $old; do
  docker stop "$c" >/dev/null # waits for stop_grace_period of the service
  docker rm "$c" >/dev/null
done
compose ps agentd

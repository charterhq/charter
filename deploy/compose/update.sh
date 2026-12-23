#!/bin/sh
# Replaces the core behind the proxy without a pause: the new one starts next to the old one, takes the work, and
# then the old one ends what it has begun and leaves. Broken off halfway, run it again: it goes on from where it is.
#   CHARTER_IMAGE=<new image> ./update.sh            cores of that image already there stay
#   CHARTER_IMAGE=<image> ./update.sh --force        replace them too: the settings have changed
#   CHARTER_CORES=2                                  how many cores there are after it, 1 by default
set -eu
cd "$(dirname "$0")"
compose() { docker compose -f charter.yml -f proxy.yml "$@"; }
cores=${CHARTER_CORES:-1}

image=$(compose config agentd | awk '$1 == "agentd:" { found = 1 } found && $1 == "image:" { print $2; exit }')
docker image inspect "$image" >/dev/null 2>&1 || docker pull "$image"
want=$(docker image inspect --format '{{.Id}}' "$image")

# a stopped core of a broken update would be started again in place of a new one
compose rm -f agentd >/dev/null 2>&1

before=$(compose ps -q agentd)
if [ -z "$before" ]; then
  compose up -d --scale agentd="$cores" --wait
  exit
fi
# the cores --force is to replace: kept until it is done, so a broken one goes on with or without --force
if [ "${1:-}" = --force ]; then echo "$before" >>.replace; fi
new='' old='' leaving='' running=0 fresh=0
for c in $before; do
  running=$((running + 1))
  if [ "$(docker exec "$c" /usr/local/bin/agentctl ready 2>/dev/null)" = draining ]; then
    leaving="$leaving $c" # told to stop by the broken update: neither a new core nor one to stop again
  elif [ "$fresh" -lt "$cores" ] && ! grep -qsx "$c" .replace &&
    [ "$(docker inspect --format '{{.Image}}' "$c")" = "$want" ]; then
    new="$new $c" fresh=$((fresh + 1))
  else
    old="$old $c"
  fi
done

if [ "$fresh" -lt "$cores" ]; then
  compose up -d --no-deps --no-recreate --scale agentd=$((running + cores - fresh)) agentd || true
  for c in $(compose ps -aq agentd); do
    case " $(echo $before) " in *" $c "*) ;; *) new="$new $c" fresh=$((fresh + 1)) ;; esac
  done
fi

# ready says whether a core takes requests, waiting while it starts; one that ends or starts over is not
ready() {
  while :; do
    case $(docker inspect --format '{{.RestartCount}} {{.State.Status}} {{.State.Health.Status}}' "$1" 2>/dev/null) in
      "0 running healthy") return 0 ;;
      "0 running starting") sleep 1 ;;
      *) return 1 ;;
    esac
  done
}
good=0
for c in $new; do
  if ready "$c"; then
    good=$((good + 1))
  else
    case " $(echo $before) " in
      *" $c "*) ;; # it may have work: only a core started just now is removed
      *)
        docker logs --tail 20 "$c" >&2 || true
        docker rm -f "$c" >/dev/null
        ;;
    esac
  fi
done
if [ "$good" -lt "$cores" ]; then
  echo "the new core is not ready, nothing else is stopped" >&2
  exit 1
fi
for c in $old; do
  docker stop "$c" >/dev/null # waits for stop_grace_period of the service
  docker rm "$c" >/dev/null
done
for c in $leaving; do
  docker wait "$c" >/dev/null # another signal would cut the steps it is ending
  docker rm "$c" >/dev/null
done
rm -f .replace
compose ps agentd

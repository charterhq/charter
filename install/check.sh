#!/usr/bin/env bash
# Runs install.sh for real with a local image: a new install without a model, a second run that adds one and keeps
# the secrets, another folder and a lost .env, which it must refuse.
#   docker build -t charter:check . && install/check.sh charter:check
# Needs docker, curl and jq, and that no Charter of the installer is on this machine. Removes what it made.
set -euo pipefail
image=${1:?image of the core}
here=$(cd "$(dirname "$0")" && pwd)
if [[ -n "$(docker ps -aq --filter label=com.docker.compose.project=charter)" ]] || docker volume inspect charter_postgres >/dev/null 2>&1; then
  echo "a Charter of the installer is here already, the check would touch it" >&2
  exit 1
fi
work=$(mktemp -d) port=${CHECK_PORT:-8099}
export CHARTER_COMPOSE_FILE="$here/../deploy/compose/release.yml" CHARTER_IMAGE="$image"
dir="$work/charter"
cleanup() { [[ ! -f "$dir/compose.yaml" ]] || (cd "$dir" && docker compose down -v >/dev/null 2>&1) || true; rm -rf "$work"; }
trap cleanup EXIT
fail() { echo "FAIL: $*" >&2; cat "$work/log" >&2; exit 1; }
install() { sh "$here/install.sh" --yes "$@" >"$work/log" 2>&1; }
says() { grep -qF -- "$1" "$work/log" || fail "the installer does not say: $1"; }
secrets() { grep -E '^(POSTGRES_PASSWORD|CHARTER_APP_PASSWORD|CHARTER_API_TOKENS)=' "$dir/.env"; }
status() { curl -fsS -H "Authorization: Bearer $(sed -n 's/^CHARTER_API_TOKENS=admin://p' "$dir/.env")" "http://127.0.0.1:$port/v1/status"; }

install --dir "$dir" --port "$port" --hide-token || fail "a new install"
says "No model yet"
! grep -qF "$(sed -n 's/^CHARTER_API_TOKENS=admin://p' "$dir/.env")" "$work/log" || fail "the token is shown in spite of --hide-token"
[[ -n "$(find "$dir/.env" -perm 600)" ]] || fail ".env is readable by others"
[[ "$(grep '^CHARTER_FOLDER=' "$dir/.env")" == "CHARTER_FOLDER='$(cd "$dir" && pwd -P)'" ]] || fail "the folder in .env: $(grep CHARTER_FOLDER "$dir/.env")"
status | jq -e '.tenancy.rls == "on" and .drivers.model.configured == false' >/dev/null || fail "the new install: $(status)"
before=$(secrets)

# shellcheck disable=SC2016 # the dollar sign is a part of the key
CHARTER_MODEL_URL=http://localhost:9/v1 CHARTER_MODEL_KEY='a$b$HOME c' CHARTER_MODEL=m1 install --dir "$dir" || fail "the second run"
says "Sign in as before"
[[ "$(secrets)" == "$before" ]] || fail "the second run changed the secrets"
status | jq -e '.drivers.model.configured' >/dev/null || fail "no model after the second run"
inside=$(docker inspect charter-agentd-1 | jq -r '.[0].Config.Env[]')
[[ "$(grep -c '^CHARTER_FOLDER=' "$dir/.env")" == 1 ]] || fail "the second run wrote the folder again"
# shellcheck disable=SC2016
for want in "CHARTER_FOLDER=$(cd "$dir" && pwd -P)" 'CHARTER_MODEL_KEY=a$b$HOME c' 'CHARTER_MODEL_URL=http://host.docker.internal:9/v1'; do
  grep -qxF -- "$want" <<<"$inside" || fail "the core did not get $want"
done

! install --dir "$work/other" --port 8098 || fail "a second Charter in another folder"
says "already runs from"
(cd "$dir" && docker compose down >/dev/null 2>&1)
! install --dir "$work/third" --port 8098 || fail "a new install over a database without its passwords"
says "charter_postgres"
echo "OK: install.sh checked"

#!/usr/bin/env bash
# Checks the quick start end to end: from `up` to an answer of the reference builder in under five
# minutes, with only Postgres and the core running; then what the core says when a setting is missing.
#
#   QS_MODEL_URL=https://api.example.com/v1 QS_MODEL_KEY=... QS_MODEL=... deploy/compose/quickstart-check.sh
#
# Needs docker, curl and jq. CHARTER_IMAGE picks the image (charter:local builds it from this checkout).
# QS_KEEP=1 leaves the stack running; otherwise it is removed with its volume at the end.
set -euo pipefail

cd "$(dirname "$0")"
: "${QS_MODEL_URL:?set QS_MODEL_URL, the base address of an OpenAI-compatible provider}"
: "${QS_MODEL_KEY:?set QS_MODEL_KEY}"
: "${QS_MODEL:?set QS_MODEL, the model to run the builder on}"
TOKEN="qs-$(head -c 16 /dev/urandom | od -An -tx1 | tr -d ' \n')"
PASSWORD="pg-$(head -c 12 /dev/urandom | od -An -tx1 | tr -d ' \n')"
APP_PASSWORD="app-$(head -c 12 /dev/urandom | od -An -tx1 | tr -d ' \n')"
BASE=http://127.0.0.1:8080
compose() { docker compose -f quickstart.yml "$@"; }
fail() { echo "FAIL: $*" >&2; compose logs --tail 50 agentd >&2 || true; exit 1; }
api() { curl -sS -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' "$@"; }

# write_env KEY=VALUE...: quickstart.env from the example with the given values; KEY= drops the line.
write_env() {
  local line key out=quickstart.env
  : >"$out"
  while IFS= read -r line; do
    key="${line%%=*}"
    for kv in "$@"; do
      if [[ "${kv%%=*}" == "$key" && "$line" != \#* ]]; then
        line="$kv"
        [[ -z "${kv#*=}" ]] && line=""
      fi
    done
    [[ -n "$line" ]] && printf '%s\n' "$line" >>"$out"
  done <quickstart.env.example
  return 0
}

GOOD=(
  "CHARTER_MODEL_URL=$QS_MODEL_URL" "CHARTER_MODEL_KEY=$QS_MODEL_KEY" "CHARTER_MODEL=$QS_MODEL"
  "CHARTER_API_TOKENS=admin:$TOKEN" "POSTGRES_PASSWORD=$PASSWORD" "CHARTER_APP_PASSWORD=$APP_PASSWORD"
  "CHARTER_DATABASE_URL=postgres://charter_app:$APP_PASSWORD@postgres:5432/charter?sslmode=disable"
  "CHARTER_MIGRATE_DATABASE_URL=postgres://charter:$PASSWORD@postgres:5432/charter?sslmode=disable"
)

cleanup() { [[ "${QS_KEEP:-}" == 1 ]] || compose down -v >/dev/null 2>&1 || true; }
trap cleanup EXIT

# wait_for SECONDS COMMAND...: retries the command once a second until it succeeds.
wait_for() {
  local until=$((SECONDS + $1)); shift
  until "$@" >/dev/null 2>&1; do
    ((SECONDS < until)) || return 1
    sleep 1
  done
}
model_on() { api "$BASE/v1/status" | jq -e '.drivers.model.configured == true'; }
status_up() { api "$BASE/v1/status" | jq -e '.drivers'; }

# 1. the happy path
write_env "${GOOD[@]}"
start=$SECONDS
compose up -d
wait_for 240 model_on || fail "the core did not come up with the model configured"

obj=$(api -X POST "$BASE/v1/agents/builder/objects" -d '{"connection":"platform","title":"Quick start check"}' | jq -r .id)
[[ "$obj" != null && -n "$obj" ]] || fail "no builder object"
conv=$(api -X POST "$BASE/v1/objects/$obj/conversations" -d '{}' | jq -r .conversation.id)
[[ "$conv" != null && -n "$conv" ]] || fail "no conversation"
run=$(api -X POST "$BASE/v1/objects/$obj/conversations/$conv/messages" \
  -d '{"message_id":"qs-1","text":"I need an agent that sorts incoming support tickets by category. Today a person does it by hand, about 200 tickets a day."}' | jq -r .run_id)
[[ "$run" != null && -n "$run" ]] || fail "the message was not taken"
answered() {
  api "$BASE/v1/objects/$obj/conversations/$conv/messages" |
    jq -e --arg run "$run" '.messages[] | select(.role == "agent" and .run_id == $run and .status == "done" and (.text | length) > 0)'
}
wait_for $((300 - (SECONDS - start))) answered || fail "no answer of the builder within five minutes of up"
echo "answer of the builder in $((SECONDS - start)) s"
# the core works as charter_app: the policies of organizations hold it
api "$BASE/v1/status" | jq -e '.tenancy.rls == "on" and .tenancy.reason == ""' >/dev/null ||
  fail "the core passes the policies by: $(api "$BASE/v1/status" | jq -c .tenancy)"

api "$BASE/v1/runs?agent=builder" | jq -e --arg run "$run" '.runs[] | select(.id == $run and .status == "ok")' >/dev/null ||
  fail "the run of the builder did not end ok"
running=$(compose ps --status running --services | sort | tr '\n' ' ')
[[ "$running" == "agentd postgres " ]] || fail "running services: $running, want agentd and postgres"
[[ "$(compose ps -a --format json builder | jq -rs '.[0].ExitCode')" == 0 ]] || fail "the builder package was not applied"

# 2. without a model key the core runs, names the setting, and a run fails at once
write_env "${GOOD[@]}" "CHARTER_MODEL_KEY="
compose up -d --no-deps --force-recreate agentd
wait_for 60 status_up || fail "the core did not come up without a model key"
api "$BASE/v1/status" | jq -e '.drivers.model.configured == false and (.drivers.model.missing | index("CHARTER_MODEL_KEY"))' >/dev/null ||
  fail "/v1/status does not name CHARTER_MODEL_KEY"
run=$(api -X POST "$BASE/v1/objects/$obj/conversations/$conv/messages" -d '{"message_id":"qs-2","text":"Hello"}' | jq -r .run_id)
failed() { api "$BASE/v1/runs?agent=builder" | jq -e --arg run "$run" '.runs[] | select(.id == $run and .status == "failed" and (.error | contains("CHARTER_MODEL_KEY")))'; }
wait_for 30 failed || fail "a run without a model key did not fail with the setting named"

# 3. without CHARTER_PUBLIC_URL the login page learns what is missing
write_env "${GOOD[@]}" "CHARTER_PUBLIC_URL="
compose up -d --no-deps --force-recreate agentd
wait_for 60 status_up || fail "the core did not come up without CHARTER_PUBLIC_URL"
curl -sS "$BASE/v1/auth/config" | jq -e '.missing == ["CHARTER_PUBLIC_URL"]' >/dev/null || fail "/v1/auth/config does not name CHARTER_PUBLIC_URL"

# 4. with the example token the core does not start and says why
write_env "${GOOD[@]}" "CHARTER_API_TOKENS=admin:change-me"
if out=$(compose run --rm --no-deps agentd serve 2>&1); then fail "the core started with the example token"; fi
grep -q "CHARTER_API_TOKENS" <<<"$out" || fail "the log does not name CHARTER_API_TOKENS: $out"

echo "OK: quick start checked"

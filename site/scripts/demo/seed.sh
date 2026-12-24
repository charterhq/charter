#!/usr/bin/env bash
# Fills the demo database charter_demo (dev Postgres on :55432) with believable agents and two weeks
# of runs, and starts agentd on http://127.0.0.1:8096/ui/ over it: the source of the screenshots of
# the site (site/scripts/demo/shoot.mjs). It touches no other database. Run from the repo root:
#   docker compose -f deploy/compose/dev.yml up -d postgres
#   docker build -t charter:demo .
#   site/scripts/demo/seed.sh
# Needs Docker and Go. CHARTER_IMAGE picks the agentd image (charter:demo), CHARTER_PG_CONTAINER the
# Postgres container of the dev compose (compose-postgres-1).
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
image=${CHARTER_IMAGE:-charter:demo}
container=${CHARTER_PG_CONTAINER:-compose-postgres-1}
pg() { docker exec -i "$container" psql -U charter -v ON_ERROR_STOP=1 -q "$@"; }
url() { echo "postgres://charter:charter@localhost:55432/$1?sslmode=disable"; }
# the core works as charter_app, a role of rows only; charter owns the schema and migrates it (spec 022)
pg -d postgres -c "DO \$\$ BEGIN IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'charter_app') THEN
  CREATE ROLE charter_app LOGIN PASSWORD 'charter_app'; END IF; END \$\$"

# the stored package of examples/ticket-triage, its active variant and a grant surface, from a scratch base
pg -d postgres -c "DROP DATABASE IF EXISTS charter_demo_pkg" -c "CREATE DATABASE charter_demo_pkg"
go run ./cmd/journalgen -url "$(url charter_demo_pkg)" -runs 3 -agents 3 -steps 1 -section examples/ticket-triage >/dev/null
pkg=$(pg -d charter_demo_pkg -Atc "SELECT package FROM agent_versions WHERE agent = 'agent-02' AND version = '1.0.0'")
active=$(pg -d charter_demo_pkg -Atc "SELECT package FROM agent_versions WHERE agent = 'agent-03' AND version = '1.0.0'")
surface=$(pg -d charter_demo_pkg -Atc "SELECT surface FROM connection_live WHERE agent = 'agent-03'")
pg -d postgres -c "DROP DATABASE charter_demo_pkg"

docker rm -f charter-demo >/dev/null 2>&1 || true
pg -d postgres -c "DROP DATABASE IF EXISTS charter_demo" -c "CREATE DATABASE charter_demo"
go run ./cmd/journalgen -url "$(url charter_demo)" -runs 0 >/dev/null # migrations
pg -d charter_demo -v pkg="$pkg" -v active="$active" < "$here/seed.sql"
go run ./cmd/journalgen -url "$(url charter_demo)" -runs 6000 -agents 0 -days 14 -steps 8 -errors 0.03 >/dev/null
pg -d charter_demo -v surface="$surface" < "$here/after.sql"
# the builder, so "Create agent" opens a draft with its greeting and the map of the brief
CHARTER_DATABASE_URL="$(url charter_demo)" CHARTER_API_TOKENS=ops:ops-token-0123456789 CHARTER_PLATFORM=ops \
  go run ./cmd/agentd apply examples/builder >/dev/null 2>&1

# agentd over the demo base; a model address so the UI does not warn that no model is configured
host=()
[ "$(uname)" = Linux ] && host=(--add-host=host.docker.internal:host-gateway)
docker run -d --name charter-demo --restart unless-stopped -p 127.0.0.1:8096:8080 ${host[@]+"${host[@]}"} \
  -e CHARTER_DATABASE_URL="postgres://charter_app:charter_app@host.docker.internal:55432/charter_demo?sslmode=disable" \
  -e CHARTER_MIGRATE_DATABASE_URL="postgres://charter:charter@host.docker.internal:55432/charter_demo?sslmode=disable" \
  -e CHARTER_API_TOKENS="ops:ops-token-0123456789" -e CHARTER_PLATFORM=ops -e CHARTER_LISTEN=:8080 \
  -e CHARTER_PUBLIC_URL=http://127.0.0.1:8096/ \
  -e CHARTER_BUILDER=builder/platform \
  -e CHARTER_MODEL_URL=http://127.0.0.1:9/v1 -e CHARTER_MODEL_KEY=demo -e CHARTER_MODEL=demo-model \
  "$image" >/dev/null

# a draft in the middle of a conversation with the builder; there is no model, so its words are ours
api() { curl -fsS -X "$1" "http://127.0.0.1:8096/v1$2" -H 'Authorization: Bearer ops-token-0123456789' -H 'Content-Type: application/json' -d "$3"; }
for _ in $(seq 30); do curl -fs http://127.0.0.1:8096/v1/auth/config >/dev/null && break; sleep 1; done
draft=$(api POST /agents/builder/objects '{"connection": "platform", "title": "On-call helper"}' | sed -E 's/.*"id":"([0-9a-f-]{36})".*/\1/')
talk=$(api POST "/objects/$draft/conversations" '{}' | sed -E 's/.*"conversation":\{[^}]*"id":"([0-9a-f-]{36})".*/\1/')
api PATCH "/objects/$draft/state" '{"fields": {
  "work": {"value": "Reads a new alert and tells the engineer on call where to start", "rev": 0},
  "trigger": {"value": "A new alert from Alertmanager", "rev": 0},
  "data": {"value": "Metrics of the last hour, the list of releases", "rev": 0}}}' >/dev/null
pg -d charter_demo -v talk="$talk" < "$here/builder.sql"
echo "demo: http://127.0.0.1:8096/ui/ (token ops-token-0123456789)"

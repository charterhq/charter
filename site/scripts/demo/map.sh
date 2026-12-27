#!/usr/bin/env bash
# Adds the agent support-desk to the running demo (site/scripts/demo/seed.sh): three scenarios, a tool
# server for the systems they reach, one run at work and one that waits for a person. It is the source of the
# picture of the map in the README, apart from seed.sh so the other screenshots stay as they are.
# Run from the repo root, again before every picture.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
container=${CHARTER_PG_CONTAINER:-compose-postgres-1}
token=ops-token-0123456789

docker rm -f charter-demo-tools >/dev/null 2>&1 || true
# in the network of the core: it takes http:// only from its own machine
docker run -d --name charter-demo-tools --network container:charter-demo -v "$here/mcp.mjs:/mcp.mjs:ro" node:22-alpine node /mcp.mjs >/dev/null
CHARTER_DATABASE_URL="postgres://charter:charter@localhost:55432/charter_demo?sslmode=disable" CHARTER_API_TOKENS=ops:$token \
  CHARTER_PLATFORM=ops go run ./cmd/agentd apply "$here/support-desk" 2>&1 | { grep ERROR >&2 && exit 1 || true; }
sleep 1
CHARTER_URL=http://127.0.0.1:8096 CHARTER_TOKEN=$token go run ./cmd/agentctl integrations apply "$here/map.yaml" >/dev/null
docker exec -i "$container" psql -U charter -d charter_demo -q < "$here/map.sql"
echo "map: http://127.0.0.1:8096/ui/?view=agents&agent=support-desk"

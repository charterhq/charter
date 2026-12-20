#!/bin/sh
# The role the core works under: neither a superuser nor the owner of the tables, so the policies that
# keep organizations apart hold it. POSTGRES_USER owns the schema and migrates it
# (CHARTER_MIGRATE_DATABASE_URL); agentd gives charter_app its rights after every migration. The image
# of postgres runs this once, on an empty volume.
set -eu
password=${CHARTER_APP_PASSWORD:-}
if [ -n "${CHARTER_APP_PASSWORD_FILE:-}" ]; then
  password=$(cat "$CHARTER_APP_PASSWORD_FILE")
fi
if [ -z "$password" ]; then
  echo "CHARTER_APP_PASSWORD is not set: no role charter_app, the core works as $POSTGRES_USER" >&2
  exit 0
fi
psql -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB" -v password="$password" <<'SQL'
CREATE ROLE charter_app LOGIN PASSWORD :'password';
SQL

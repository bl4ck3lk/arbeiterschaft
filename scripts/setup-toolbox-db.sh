#!/usr/bin/env bash
# End-to-end setup for MCP Toolbox for Databases (`toolbox/tools.yaml`).
#
# Default (run in an installation directory with .env):
#   scripts/setup-toolbox-db.sh
#   1. Rebuilds/starts db and app so pending migrations are applied
#   2. Creates/updates the least-privilege `arbeiter_ro` Postgres role and saves TOOLBOX_DB_PASSWORD in .env
#   3. Starts the `toolbox` Compose sidecar (`--profile toolbox`)
#   4. Registers `http://toolbox:5000/mcp` as `toolbox` inside arbeiterschaft and discovers its tools
#   5. Creates the example ops-analyst agent if it is absent from the database
#
# DB-role-only mode (no rebuild, sidecar start, or MCP registration):
#   scripts/setup-toolbox-db.sh --db-only
#
# Explicit container/database mode (for isolated testing):
#   scripts/setup-toolbox-db.sh --container <name> --user <admin_user> --db <db_name> --password <ro_pass>
set -euo pipefail

container=""
admin_user=""
db_name=""
ro_user="arbeiter_ro"
ro_pass=""
skip_env=0
db_only=0

while [ $# -gt 0 ]; do
  case "$1" in
    --db-only)   db_only=1; shift ;;
    --container) container="${2:?missing --container value}"; skip_env=1; db_only=1; shift 2 ;;
    --user)      admin_user="${2:?missing --user value}"; shift 2 ;;
    --db)        db_name="${2:?missing --db value}"; shift 2 ;;
    --ro-user)   ro_user="${2:?missing --ro-user value}"; shift 2 ;;
    --password)  ro_pass="${2:?missing --password value}"; shift 2 ;;
    *)           echo "unknown option: $1" >&2; exit 1 ;;
  esac
done

gen_secret() {
  if command -v openssl >/dev/null 2>&1; then
    openssl rand -hex 32
  else
    od -An -N32 -tx1 /dev/urandom | tr -d ' \n'
  fi
}

if [ "$skip_env" -eq 0 ]; then
  cd "$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
  [ -f ./.env ] || { echo "missing .env: run ./start or arbeiter setup first" >&2; exit 1; }

  if [ "$db_only" -eq 0 ]; then
    echo "Building and starting db and app (applying migrations)..."
    docker compose up --build -d db app
    app_ready=0
    for _ in $(seq 1 45); do
      if docker compose exec -T app /arbeiter browser-url >/dev/null 2>&1; then
        app_ready=1
        break
      fi
      sleep 1
    done
    if [ "$app_ready" -ne 1 ]; then
      echo "app failed to become ready; recent logs:" >&2
      docker compose logs --tail=30 app >&2
      exit 1
    fi
  fi

  set -a; . ./.env; set +a
  admin_user="${admin_user:-arbeiter}"
  db_name="${db_name:-arbeiter}"
  ro_user="${TOOLBOX_DB_USER:-$ro_user}"
  ro_pass="${ro_pass:-${TOOLBOX_DB_PASSWORD:-}}"
  if [ -z "$ro_pass" ]; then
    ro_pass="$(gen_secret)"
    umask 077
    printf '\nTOOLBOX_DB_PASSWORD=%s\n' "$ro_pass" >> ./.env
    chmod 600 ./.env
    echo "Generated TOOLBOX_DB_PASSWORD and saved it to .env."
  fi
else
  admin_user="${admin_user:-postgres}"
  db_name="${db_name:-arbeiter_test}"
  if [ -z "$ro_pass" ]; then
    ro_pass="$(gen_secret)"
  fi
fi

run_psql() {
  if [ -n "$container" ]; then
    docker exec -i "$container" psql -v ON_ERROR_STOP=1 -U "$admin_user" -d "$db_name" \
      -v ro_user="$ro_user" -v ro_pass="$ro_pass" -v db_name="$db_name"
  else
    docker compose exec -T db psql -v ON_ERROR_STOP=1 -U "$admin_user" -d "$db_name" \
      -v ro_user="$ro_user" -v ro_pass="$ro_pass" -v db_name="$db_name"
  fi
}

# Create/update the least-privilege login role and grant SELECT strictly on existing allowlisted tables.
# Sensitive tables (owner, auth_tokens, sessions, login_failures, connections, profiles, settings,
# installation, mcp_servers, mcp_tools, questions, task_nudges, run_messages) remain inaccessible.
run_psql <<'SQL'
SELECT CASE
  WHEN EXISTS (SELECT 1 FROM pg_roles WHERE rolname = :'ro_user')
    THEN format('ALTER ROLE %I WITH LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT PASSWORD %L', :'ro_user', :'ro_pass')
  ELSE format('CREATE ROLE %I WITH LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT PASSWORD %L', :'ro_user', :'ro_pass')
END
\gexec

SELECT format('GRANT CONNECT ON DATABASE %I TO %I', :'db_name', :'ro_user')
\gexec

SELECT format('GRANT USAGE ON SCHEMA public TO %I', :'ro_user')
\gexec

SELECT format('REVOKE ALL ON ALL TABLES IN SCHEMA public FROM %I', :'ro_user')
\gexec

SELECT format('REVOKE ALL ON ALL SEQUENCES IN SCHEMA public FROM %I', :'ro_user')
\gexec

SELECT format('GRANT SELECT ON %I TO %I', tablename, :'ro_user')
FROM pg_tables
WHERE schemaname = 'public'
  AND tablename IN (
    'tasks', 'runs', 'attempts', 'reservations', 'task_events',
    'tool_invocations', 'egress_log', 'definitions',
    'definition_revisions', 'skill_resources'
  )
ORDER BY tablename
\gexec
SQL

echo "Configured read-only role '$ro_user' on database '$db_name'."

if [ "$skip_env" -eq 0 ] && [ "$db_only" -eq 0 ]; then
  TOOLBOX_IMAGE="us-central1-docker.pkg.dev/database-toolbox/toolbox/toolbox:latest"
  if ! docker image inspect "$TOOLBOX_IMAGE" >/dev/null 2>&1; then
    echo "Pulling $TOOLBOX_IMAGE..."
    if ! docker pull "$TOOLBOX_IMAGE"; then
      tmp_dcfg="$(mktemp -d)"
      DOCKER_CONFIG="$tmp_dcfg" docker pull "$TOOLBOX_IMAGE"
      rm -rf "$tmp_dcfg"
    fi
  fi

  echo "Starting MCP Toolbox sidecar..."
  docker compose --profile toolbox up -d toolbox

  echo "Registering MCP server 'toolbox' (http://toolbox:5000/mcp)..."
  docker compose exec -T app /arbeiter mcp register toolbox http://toolbox:5000/mcp

  echo "Adding the ops-analyst agent if absent..."
  docker compose exec -T app /arbeiter import --seed-agent ops-analyst < toolbox/ops-analyst.example.md

  echo ""
  echo "MCP Toolbox is ready."
  echo "  Server:      toolbox (http://toolbox:5000/mcp)"
  echo "  Agent:       ops-analyst (in Definitions)"
  echo "  Open app:    ${APP_PUBLIC_ORIGIN:-http://localhost}"
elif [ "$skip_env" -eq 0 ]; then
  echo "Start MCP Toolbox: docker compose --profile toolbox up -d toolbox"
  echo "Register server:   docker compose exec -T app /arbeiter mcp register toolbox http://toolbox:5000/mcp"
fi

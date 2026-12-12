#!/usr/bin/env bash
# Back up one installation: a PostgreSQL dump and, separately, the installation key.
# Run in the installation directory (where .env lives). Usage: scripts/backup.sh [dir]
set -euo pipefail
set -a; . ./.env; set +a
out="${1:-backup-$(date +%Y%m%d-%H%M%S)}"
umask 077
mkdir -p "$out"
docker compose exec -T db pg_dump -U arbeiter -Fc arbeiter > "$out/db.dump"
docker run --rm -v "$KEY_VOLUME":/key:ro alpine cat /key/installation.key > "$out/installation.key"
echo "Wrote $out/db.dump and $out/installation.key."
echo "Store the key apart from the dump, with restricted access: anyone holding both can decrypt the provider keys."

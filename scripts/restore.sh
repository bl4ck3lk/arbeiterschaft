#!/usr/bin/env bash
# Restore a backup into the FRESH volumes of a new installation (run `arbeiter setup`
# first, in a new directory, and do not start the app). Usage: scripts/restore.sh <backup-dir>
set -euo pipefail
dir="${1:?usage: scripts/restore.sh <backup-dir>}"
set -a; . ./.env; set +a
[ -f "$dir/db.dump" ] || { echo "missing $dir/db.dump" >&2; exit 1; }
docker compose up -d db
for _ in $(seq 1 40); do docker compose exec -T db pg_isready -U arbeiter >/dev/null 2>&1 && break; sleep 1; done
if [ -f "$dir/installation.key" ]; then
  docker run --rm -v "$KEY_VOLUME":/key -v "$(cd "$dir" && pwd)":/in:ro alpine sh -c \
    'cp /in/installation.key /key/installation.key && chown 65532:65532 /key /key/installation.key && chmod 600 /key/installation.key'
else
  echo "No installation.key in $dir: the app will refuse to start until a matching key is restored, or credential-reset is run." >&2
fi
docker compose exec -T db pg_restore -U arbeiter -d arbeiter --no-owner < "$dir/db.dump"
docker compose up -d app
echo "Restored. Open $APP_PUBLIC_ORIGIN"

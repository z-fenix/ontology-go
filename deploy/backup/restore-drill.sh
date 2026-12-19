#!/usr/bin/env bash
# Restores the backups into containers of their own, compares the databases with each other, with the attachments in the
# backup and with the master keys, and says how long that took and how many changes a loss would have cost. It only
# reads the backups and does not touch the platform, so it can run at any time (docs/backup-and-restore.md).
#
#   deploy/backup/restore-drill.sh            everything that was archived
#   deploy/backup/restore-drill.sh [time]     the state at a time such as "2026-12-19 08:30:00+08"
#
# The ONTO_BACKUP_* variables say where the backups are, see docker-compose.backup.yaml. Without them it takes those of
# the development stack on this machine. For backups of another platform set also ONTO_BACKUP_PG_USER, ONTO_RECOVERY_DSN
# and ONTO_FGA_DATASTORE_URI (the host is "postgres"), ONTO_FGA_STORE_ID and the two master keys.
set -euo pipefail
cd "$(dirname "$0")/../.."

project=ontology-restore-drill-$$
export ONTO_BACKUP_S3_ENDPOINT=${ONTO_BACKUP_S3_ENDPOINT:-http://host.docker.internal:${ONTO_BACKUP_STORE_PORT:-9002}}
export ONTO_BACKUP_ARCHIVE_MODE=off # what the copy writes must not get into the archive
export ONTO_PG_PORT=0 ONTO_FGA_PORT=0
compose() { docker compose -p "$project" -f docker-compose.dev.yaml -f docker-compose.backup.yaml "$@"; }
trap 'compose down -v --remove-orphans >/dev/null 2>&1' EXIT

began=$(date +%s)
compose run --rm --no-deps -T postgres-backup restore "$@"
compose up -d --no-deps postgres
compose exec -T postgres postgres-backup wait || {
  compose logs --tail 30 postgres >&2
  exit 1
}
seconds=$(($(date +%s) - began))
lost=$(compose exec -T postgres sh -c "psql -U \"\$PGBACKREST_PG1_USER\" -d postgres -XAtc \"SELECT $began - floor(extract(epoch FROM pg_last_xact_replay_timestamp()))\"")
compose up -d --no-deps --wait openfga
ready=true
compose run --rm --no-deps -T recovery || ready=false

echo "restored in $seconds seconds; the last change is ${lost:-?} seconds older than the start of this drill"
$ready

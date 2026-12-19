#!/usr/bin/env bash
# Backs up and restores, with pgBackRest, the PostgreSQL instance whose data directory and socket this container has:
# the databases of the platform, of OpenFGA and of Temporal together.
#
#   postgres-backup loop             take a backup whenever one is due, for ever
#   postgres-backup run              take one now: everything once in BACKUP_FULL_DAYS, else what has changed
#   postgres-backup status           fail if more than five minutes could be lost, or if backups are overdue
#   postgres-backup restore [time]   restore the data directory of a stopped instance: everything that was archived, or
#                                    the state at a time such as "2026-12-19 08:30:00+08"
#   postgres-backup wait             wait until a restored instance has replayed the archive and accepts changes
set -euo pipefail

interval=${BACKUP_INTERVAL:-21600}        # seconds between two backups
full_days=${BACKUP_FULL_DAYS:-7}
max_waiting=${BACKUP_MAX_WAITING:-240}    # seconds a finished WAL segment may wait for the archive
export PGUSER=${PGBACKREST_PG1_USER:-postgres} PGDATABASE=postgres

# The stanza has to be an argument: restore writes the arguments, but not the environment, into the command with which
# PostgreSQL then reads the archive.
pgbackrest() { command pgbackrest --stanza="${BACKUP_STANZA:-ontology}" "$@"; }

log() { echo "$(date -u +%FT%TZ) postgres-backup: $*" >&2; }

# age prints how many seconds ago the latest complete backup ended, of those whose type matches $1. Nothing if none.
age() {
  pgbackrest info --output=json |
    jq -r --arg type "$1" '[.[].backup[]? | select(.error != true and (.type | test($type))) | .timestamp.stop] | max // empty | now - . | floor'
}

run() {
  pgbackrest stanza-create || return
  local full type=incr
  full=$(age full) || return
  if [[ -z $full || $full -ge $((full_days * 86400)) ]]; then type=full; fi
  log "$type backup"
  pgbackrest --type="$type" backup || return
  log "done"
}

loop() {
  trap 'exit 0' TERM INT
  local last wait
  while true; do
    wait=60 # after a failure
    if last=$(age .); then
      if [[ -n $last && $last -lt $interval ]]; then wait=$((interval - last)); elif run; then wait=$interval; fi
    fi
    sleep "$wait" &
    wait $!
  done
}

status() {
  local waiting last
  waiting=$(psql -XAtc "SELECT CASE WHEN current_setting('archive_mode') = 'off' THEN 'off' ELSE
    (SELECT coalesce(extract(epoch FROM now() - min(modification)), 0)::bigint::text FROM pg_ls_archive_statusdir() WHERE name LIKE '%.ready') END")
  last=$(age .)
  if [[ $waiting == off ]]; then
    log "PostgreSQL does not archive (archive_mode=off)"
    return 1
  elif ((waiting > max_waiting)); then
    log "the WAL of $waiting seconds ago is not archived yet"
    return 1
  elif [[ -z $last ]]; then
    log "there is no backup yet"
    return 1
  elif ((last > 2 * interval)); then
    log "the latest backup is $last seconds old"
    return 1
  fi
}

restore() {
  local options=(--delta) # files that are there already are only replaced if they differ
  if [[ -n ${1:-} ]]; then options+=(--type=time --target="$1" --target-action=promote); fi
  mkdir -p -m 700 "$PGDATA"
  log "restoring ${1:-everything that was archived}"
  pgbackrest "${options[@]}" restore
  log "restored; PostgreSQL replays the archive when it starts"
}

await() {
  until [[ $(psql -XAtc 'SELECT pg_is_in_recovery()' 2>/dev/null) == f ]]; do sleep 1; done
}

case ${1:-} in
loop | run | status) "$1" ;;
wait) await ;;
restore) restore "${2:-}" ;;
*)
  sed -n '2,/^set /s/^# \{0,1\}//p' "$0" >&2
  exit 2
  ;;
esac

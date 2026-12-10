#!/bin/sh
# One backup run: dump the database, store the dump and the preserved files
# (/data) as one restic snapshot, then apply the retention policy and check
# the repository. Safe to run by hand: docker compose ... exec backup backup.sh
set -eu

if [ -f /run/backup.env ]; then
	. /run/backup.env
fi

# A run still going (a slow upload) makes the next one wait instead of
# competing for the repository lock.
exec 9> /tmp/backup.lock
flock 9

log() { echo "backup: $(date -u +%FT%TZ) $*"; }

# The first run against an empty destination creates the repository.
if ! restic cat config > /dev/null 2>&1; then
	log "initialising repository"
	restic init
fi

dump_dir=/tmp/dump
rm -rf "$dump_dir"
mkdir -p "$dump_dir"
trap 'rm -rf "$dump_dir"' EXIT

# Plain SQL rather than pg_dump's compressed format: restic compresses and
# deduplicates it, so a night that changed little uploads little.
log "dumping the database"
pg_dump --no-owner --no-privileges > "$dump_dir/linkvault.sql"

log "uploading"
restic backup --tag linkvault --host linkvault "$dump_dir" /data

restic forget --tag linkvault --host linkvault \
	--keep-daily "${RESTIC_KEEP_DAILY:-7}" \
	--keep-weekly "${RESTIC_KEEP_WEEKLY:-4}" \
	--keep-monthly "${RESTIC_KEEP_MONTHLY:-12}" \
	--prune
restic check
log "done"

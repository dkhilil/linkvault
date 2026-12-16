#!/bin/sh
# One backup run: dump the database, store the dump, the preserved files
# (/data) and the instance's .env as one restic snapshot, then check the
# repository. .env holds NEXTAUTH_SECRET, without which a restored instance
# signs everyone out and can't decrypt the Google Drive connections; the
# snapshot is encrypted with RESTIC_PASSWORD like the rest. Old snapshots
# are pruned where the repository is kept, not here: this server can only
# add to an append-only repository, so whoever takes it over can't delete
# the backups. Safe to run by hand: docker compose ... exec backup backup.sh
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
restic backup --tag linkvault --host linkvault "$dump_dir" /data /instance/.env

restic check
log "done"

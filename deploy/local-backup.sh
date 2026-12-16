#!/bin/sh
# A second backup on another local disk (a USB drive, say), for a restore
# without the off-site repository: the same snapshot as the nightly off-site
# one (database dump, data/ and .env), in a restic repository on that disk,
# encrypted with RESTIC_PASSWORD, so a shared or lost disk gives nothing away.
# Snapshots kept: one a day for a week, one a week for a month.
#
# The repository has to exist already (created once with --init), so a disk
# that isn't mounted makes the run fail instead of filling the system disk
# under the empty mount point. Needs the backup service (COMPOSE_PROFILES).
# Prints one line when done; exits 1 on failure.
#
# Run from anywhere: deploy/local-backup.sh [--init] <directory on the other disk>
set -eu
init=
if [ "${1:-}" = --init ]; then
	init=1
	shift
fi
repo=${1:?usage: deploy/local-backup.sh [--init] <directory on the other disk>}
cd "$(dirname "$0")/.."

# Runs in a one-off container of the backup service: its restic, its
# pg_dump, the password, data/ and .env (read-only), with the repository at
# /local.
backup() {
	docker compose --env-file .env -f deploy/compose.yaml run --rm -T --no-deps \
		-v "$(realpath "$repo"):/local" backup sh -c "$1"
}

if [ -n "$init" ]; then
	[ -d "$repo" ] || { echo "local backup: $repo is missing" >&2; exit 1; }
	backup 'restic -r /local init'
	exit
fi

[ -f "$repo/config" ] || { echo "local backup: no repository in $repo (is the disk mounted? first run: --init)" >&2; exit 1; }

backup '
	set -eu
	mkdir -p /tmp/dump
	pg_dump --no-owner --no-privileges > /tmp/dump/linkvault.sql
	restic -r /local backup -q --tag linkvault --host linkvault /tmp/dump /data /instance/.env
	restic -r /local forget -q --tag linkvault --host linkvault --keep-daily 7 --keep-weekly 4 --prune
	restic -r /local check -q
'
echo "local backup: $(date +%FT%T%z) done, repository $(du -sh "$repo" | cut -f1)"

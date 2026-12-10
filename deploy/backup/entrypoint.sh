#!/bin/sh
# Runs backup.sh on RESTIC_SCHEDULE (cron syntax, UTC) with busybox crond.
# Any other command (`restic snapshots`, `backup.sh`) runs as given.
set -eu

if [ "$#" -gt 0 ]; then
	exec "$@"
fi

# crond starts jobs with an empty environment, so backup.sh reads the
# container's settings from this file.
umask 077
export -p > /run/backup.env

# Job output goes to crond's stdout/stderr, which is what `docker logs` shows.
# crond's PATH lacks /usr/local/bin, hence the full path.
echo "${RESTIC_SCHEDULE:-30 3 * * *} /usr/local/bin/backup.sh > /proc/1/fd/1 2> /proc/1/fd/2" > /etc/crontabs/root
echo "backup: scheduled at '${RESTIC_SCHEDULE:-30 3 * * *}' (UTC) to ${RESTIC_REPOSITORY}"
exec crond -f -l 8

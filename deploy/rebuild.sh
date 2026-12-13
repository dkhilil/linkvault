#!/bin/sh
# Rebuilds the LinkVault images on the newest base images and restarts what
# changed, for the fixes that arrive without a code change: Debian's packages
# (Chromium, fonts, curl), Go's patch releases, PostgreSQL's minor releases,
# Caddy and restic. The app is rolled back to its previous image when the new
# one doesn't become healthy. Prints one line per step; exits 1 on failure.
#
# Run from anywhere: deploy/rebuild.sh
set -eu
cd "$(dirname "$0")/.."

compose() { docker compose --env-file .env -f deploy/compose.yaml "$@"; }
# Runs a command, showing its output only when it fails (Compose's -q still
# prints progress).
quiet() {
	out=$("$@" 2>&1) || { printf '%s\n' "$out"; return 1; }
}
image_id() { docker image inspect -f '{{.Id}}' "$1" 2>/dev/null || true; }
chromium() { docker run --rm --entrypoint dpkg-query "$1" -W -f '${Version}' chromium-headless-shell 2>/dev/null || echo '?'; }
postgres_version() { docker run --rm --entrypoint postgres linkvault-postgres:latest --version 2>/dev/null | awk '{print $NF}'; }

wait_healthy() {
	container=$(compose ps -q linkvault)
	for _ in $(seq 60); do
		[ "$(docker inspect -f '{{.State.Health.Status}}' "$container" 2>/dev/null)" = healthy ] && return 0
		sleep 5
	done
	return 1
}

# The images this deployment builds, besides the app: PostgreSQL (with
# pgvector), and Caddy and the backup only when their profile is on.
extra="postgres"
for service in caddy backup; do
	compose config --services | grep -qx "$service" && extra="$extra $service"
done

old_app=$(image_id linkvault:latest)
old_chromium=$(chromium linkvault:latest)
old_postgres=$(postgres_version)
[ -n "$old_app" ] && docker tag linkvault:latest linkvault:prev

# The runtime stage is rebuilt from scratch: its apt layer would otherwise stay
# cached with the packages of the last build, even with a newer base image.
# The other stages rebuild when their pulled base image changed.
quiet docker build --pull --no-cache-filter main-app -t linkvault:latest .
# PostgreSQL (pgvector compiled in), Caddy (built with its DNS plugin) and
# the backup (restic from Alpine) are small, so they are rebuilt whole.
quiet compose build --pull --no-cache $extra
quiet compose pull --ignore-buildable

new_app=$(image_id linkvault:latest)
new_chromium=$(chromium linkvault:latest)
if [ "$new_app" = "$old_app" ]; then
	echo "app: unchanged"
elif [ "$new_chromium" = "$old_chromium" ]; then
	echo "app: rebuilt, Chromium $new_chromium unchanged"
else
	echo "app: rebuilt, Chromium $old_chromium -> $new_chromium"
fi
new_postgres=$(postgres_version)
[ "$new_postgres" = "$old_postgres" ] || echo "PostgreSQL $old_postgres -> $new_postgres"

compose up -d --remove-orphans > /dev/null 2>&1
if wait_healthy; then
	docker image prune -f > /dev/null
	echo "LinkVault rebuild: OK"
	exit 0
fi

if [ -n "$old_app" ] && [ "$new_app" != "$old_app" ]; then
	docker tag linkvault:prev linkvault:latest
	compose up -d linkvault > /dev/null 2>&1
	if wait_healthy; then
		echo "LinkVault rebuild: FAILED, the new app image was not healthy; rolled back"
	else
		echo "LinkVault rebuild: FAILED, not healthy even after rolling back"
	fi
else
	echo "LinkVault rebuild: FAILED, the app is not healthy"
fi
exit 1

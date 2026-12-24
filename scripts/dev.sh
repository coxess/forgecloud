#!/bin/sh
# Migrates the database, then runs the Control Plane and the dashboard until
# interrupted. PostgreSQL must already be running: this script never starts it.
# The URL comes from FORGECLOUD_DATABASE_URL, else .tools/test-database-url,
# else the file an earlier run wrote. The dashboard reloads on change, the
# server does not.
#
# GO names the go command.
set -eu
umask 077
cd "$(dirname "$0")/.."
dev=$PWD/.tools/dev

if [ ! -f .env ]; then
	echo "dev.sh: .env is missing, run task setup (sh scripts/dev-setup.sh) first" >&2
	exit 1
fi
# The URL is read before .env, so that it cannot be overridden by the file.
url=${FORGECLOUD_DATABASE_URL:-}
set -a
. ./.env
set +a

if [ -z "$url" ] && [ -f .tools/test-database-url ]; then
	url=$(cat .tools/test-database-url)
fi
if [ -n "$url" ]; then
	printf '%s\n' "$url" >"$FORGECLOUD_DATABASE_URL_FILE"
elif [ ! -s "$FORGECLOUD_DATABASE_URL_FILE" ]; then
	echo "dev.sh: no database. Set FORGECLOUD_DATABASE_URL to a running PostgreSQL 18 server." >&2
	exit 1
fi
unset FORGECLOUD_DATABASE_URL

"${GO:-go}" build -o "$dev/forgecloud-server" ./cmd/forgecloud-server
"$dev/forgecloud-server" migrate

server=
web=
stop() {
	trap - EXIT INT TERM HUP
	for pid in $web $server; do
		kill "$pid" 2>/dev/null || true
	done
	wait
}
trap stop EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM

"$dev/forgecloud-server" serve &
server=$!
(cd web && exec bun run dev) &
web=$!

echo "Dashboard: $FORGECLOUD_PUBLIC_URL"
echo "First run: create a setup token in another terminal, see docs/06-development."

# POSIX sh cannot wait for whichever child ends first.
while kill -0 "$server" 2>/dev/null && kill -0 "$web" 2>/dev/null; do
	sleep 1
done
exit 1

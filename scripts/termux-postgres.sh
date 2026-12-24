#!/data/data/com.termux/files/usr/bin/bash
# Starts a private PostgreSQL for ForgeCloud development and tests.
# Run this in Termux itself, NOT inside proot: PostgreSQL inside proot freezes
# the machine. It only listens on 127.0.0.1 and uses its own data directory, so
# an existing PostgreSQL installation is not touched.
#
# Stop it with: pg_ctl -D "$HOME/.forgecloud-pg" stop
set -eu

case "$(uname -r)" in
*PRoot*)
	echo "Run this in Termux, not inside proot." >&2
	exit 1
	;;
esac
if ! command -v pkg >/dev/null; then
	echo "This script is for Termux." >&2
	exit 1
fi

data="$HOME/.forgecloud-pg"
port=5433
repo=$(cd "$(dirname "$0")/.." && pwd)

command -v initdb >/dev/null || pkg install -y postgresql
if ! initdb --version >/dev/null; then
	echo "PostgreSQL cannot start, usually because Termux packages are partly upgraded. Run 'pkg upgrade', then this script again." >&2
	exit 1
fi

umask 077
if [ ! -f "$data/PG_VERSION" ]; then
	pwfile=$(mktemp "${TMPDIR:-$PREFIX/tmp}/forgecloud-pg.XXXXXX")
	trap 'rm -f "$pwfile"' EXIT
	head -c 24 /dev/urandom | base64 | tr '+/' '-_' | tr -d '=\n' >"$pwfile"
	# Password authentication: other Android apps can reach 127.0.0.1 too.
	initdb -D "$data" -U forgecloud --auth=scram-sha-256 --pwfile="$pwfile" --encoding=UTF8
	cp "$pwfile" "$data/forgecloud.password"
fi

if ! pg_ctl -D "$data" status >/dev/null 2>&1; then
	pg_ctl -D "$data" -l "$data/server.log" -w \
		-o "-p $port -c listen_addresses=127.0.0.1 -k $data" start
fi

mkdir -p "$repo/.tools"
printf 'postgres://forgecloud:%s@127.0.0.1:%s/postgres?sslmode=disable\n' \
	"$(cat "$data/forgecloud.password")" "$port" >"$repo/.tools/test-database-url"

echo
echo "PostgreSQL is running on 127.0.0.1:$port."
echo "The connection URL was written to .tools/test-database-url (not committed)."

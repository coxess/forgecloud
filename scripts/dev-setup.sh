#!/bin/sh
# Prepares a development Control Plane: a master key, the internal CA, the agent
# downloads, the dashboard packages and .env. It does not contact or start a
# database. Running it again keeps the key, the CA and an existing .env.
#
# GO names the go command.
set -eu
umask 077
cd "$(dirname "$0")/.."
repo=$PWD
dev=$repo/.tools/dev

mkdir -p "$dev/install"
if [ ! -f "$dev/master.key" ]; then
	printf '1:%s\n' "$(head -c 32 /dev/urandom | base64)" >"$dev/master.key"
fi

if [ ! -f .env ]; then
	cat >.env <<END
# Development settings, read by scripts/dev.sh. Not committed.
FORGECLOUD_PUBLIC_URL='http://localhost:3000'
FORGECLOUD_DEV_MODE='true'
FORGECLOUD_DATABASE_URL_FILE='$dev/database-url'
FORGECLOUD_MASTER_KEY_FILE='$dev/master.key'
FORGECLOUD_CA_DIR='$dev/ca'
FORGECLOUD_INSTALL_DIR='$dev/install'
END
fi

if [ ! -f "$dev/ca/ca.crt" ]; then
	FORGECLOUD_MASTER_KEY_FILE=$dev/master.key FORGECLOUD_CA_DIR=$dev/ca \
		"${GO:-go}" run ./cmd/forgecloud-server admin create-ca
fi

# Served to servers, so world readable like the installed copies.
sh deploy/install/build-agent.sh "$dev/install"
cp deploy/install/agent.sh "$dev/install/"

(cd web && bun install --frozen-lockfile)

echo
echo "Setup is done. Give task dev a PostgreSQL 18 server, either by setting"
echo "FORGECLOUD_DATABASE_URL or with .tools/test-database-url (on Android, run"
echo "scripts/termux-postgres.sh in Termux itself)."

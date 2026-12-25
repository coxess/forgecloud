#!/bin/sh
# Starts the real Control Plane, the dashboard and the front, then runs the
# browser test. It changes the host (/etc/hosts, the trust store, a systemd
# service), so run it only on a disposable machine, as browser.yml does.
#
# E2E_BIN holds the server, the agent downloads and agent.sh. The dashboard in
# web/ must be built. E2E_DATABASE_URL, E2E_GIT_URL and E2E_GIT_BRANCH are
# those of test/e2e.
set -eu
: "${E2E_BIN:?}" "${E2E_DATABASE_URL:?}" "${E2E_GIT_URL:?}" "${E2E_GIT_BRANCH:?}"
here=$(cd "$(dirname "$0")" && pwd)
work=$(mktemp -d)
logs=$here/logs
mkdir -p "$logs"

echo '127.0.0.1 forge.m1.internal' | sudo tee -a /etc/hosts >/dev/null
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -days 1 \
	-subj '/CN=forgecloud browser test' -addext 'subjectAltName=DNS:forge.m1.internal' \
	-addext 'extendedKeyUsage=serverAuth' -keyout "$work/front.key" -out "$work/front.crt" 2>/dev/null
# curl, the installer and the agent read the system store, Chromium reads NSS.
sudo cp "$work/front.crt" /usr/local/share/ca-certificates/forgecloud-front.crt
sudo update-ca-certificates >/dev/null
mkdir -p "$HOME/.pki/nssdb"
certutil -d "sql:$HOME/.pki/nssdb" -N --empty-password 2>/dev/null || true
certutil -d "sql:$HOME/.pki/nssdb" -A -t C,, -n forgecloud-front -i "$work/front.crt"

export FORGECLOUD_PUBLIC_URL=https://forge.m1.internal:8443
export FORGECLOUD_DATABASE_URL_FILE="$work/database-url"
export FORGECLOUD_MASTER_KEY_FILE="$work/master-key"
export FORGECLOUD_CA_DIR="$work/ca"
export FORGECLOUD_AGENT_ADDR=127.0.0.1:7443
export FORGECLOUD_INSTALL_DIR="$E2E_BIN"
export FORGECLOUD_DNS_RESOLVERS=127.0.0.1:5353
(
	umask 077
	echo "$E2E_DATABASE_URL" >"$FORGECLOUD_DATABASE_URL_FILE"
	echo "1:$(openssl rand -base64 32)" >"$FORGECLOUD_MASTER_KEY_FILE"
)
server=$E2E_BIN/forgecloud-server
"$server" migrate
"$server" admin create-ca
E2E_BOOTSTRAP_TOKEN=$("$server" admin create-bootstrap-token | tail -n 1)
export E2E_BOOTSTRAP_TOKEN

"$server" serve >"$logs/server.log" 2>&1 &
pids=$!
PORT=3000 HOSTNAME=127.0.0.1 NODE_ENV=production node "$here/../../web/scripts/start.mjs" >"$logs/web.log" 2>&1 &
pids="$pids $!"
node "$here/front.mjs" "$work/front.crt" "$work/front.key" >"$logs/front.log" 2>&1 &
pids="$pids $!"
# shellcheck disable=SC2086
trap 'kill $pids 2>/dev/null || true' EXIT

curl -fsS --retry 60 --retry-delay 1 --retry-all-errors https://forge.m1.internal:8443/readyz >/dev/null
curl -fsS --retry 60 --retry-delay 1 --retry-all-errors -o /dev/null https://forge.m1.internal:8443/login

cd "$here"
npx playwright test

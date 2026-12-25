#!/bin/sh
# Installs, upgrades or repairs the ForgeCloud agent on a managed server. See
# docs/07-deployment/server-provisioning.md.
#
#   curl -fsSL https://<host>/install/agent.sh -o agent.sh &&
#     sudo sh agent.sh --server <host>:7443 --ca-pin sha256:<hex>
#
# Every requirement is checked before anything is changed. Running it again
# upgrades or repairs an installation and keeps its identity and policy. The
# enrolment token is never read here: the agent reads it.
#
# FORGECLOUD_ROOT prefixes every file this script reads or writes. Only the
# tests set it.
set -eu
umask 022
export LC_ALL=C

# The checks and the agent use the local Docker socket only.
export DOCKER_HOST=unix:///var/run/docker.sock
unset DOCKER_CONTEXT DOCKER_TLS_VERIFY DOCKER_CERT_PATH

ROOT=${FORGECLOUD_ROOT:-}
CONFIG_DIR=$ROOT/etc/forgecloud-agent
ENV_FILE=$CONFIG_DIR/agent.env
POLICY_FILE=$CONFIG_DIR/policy.json
STATE_DIR=$ROOT/var/lib/forgecloud-agent
IDENTITY=$STATE_DIR/identity/identity.pem
STATUS_FILE=$STATE_DIR/status.json
BINARY=$ROOT/usr/local/bin/forgecloud-agent
UNIT=forgecloud-agent.service
UNIT_FILE=$ROOT/etc/systemd/system/$UNIT
APPARMOR_FILE=$ROOT/etc/apparmor.d/forgecloud-buildkit
TTY=$ROOT/dev/tty

SERVER= CA_PIN= TOKEN_FILE= DOWNLOAD_URL= INSTALL_DOCKER= REENROLL=
WORK= UPGRADE= ENROLLED= NEEDS_ENROLMENT= DOCKER_MISSING=

usage() {
	cat <<'EOF'
Usage: sudo sh agent.sh --server host:7443 --ca-pin sha256:<hex> [options]

Installs, upgrades or repairs the ForgeCloud agent on this server.

  --server host:port     Agent address of the Control Plane. On a rerun the
                         default is the one in /etc/forgecloud-agent/agent.env.
  --ca-pin sha256:<hex>  Pin of the Control Plane CA, with the same default.
  --token-file path      File holding the enrolment token, mode 0600. Without
                         it the agent asks for the token on the terminal.
  --install-docker       Install Docker Engine from Docker's apt repository,
                         if it is missing, without asking.
  --reenroll             Replace the identity of an enrolled server.
  --download-url url     Where to download the agent from, https only.
                         Default: https://<server host>/install
  --help                 Show this help.
EOF
}

say() { printf '%s\n' "$*"; }
warn() { printf 'agent.sh: warning: %s\n' "$*" >&2; }
die() {
	printf 'agent.sh: %s\n' "$*" >&2
	exit 1
}
usage_error() {
	printf 'agent.sh: %s\n' "$*" >&2
	printf "Run 'sh agent.sh --help' for usage.\n" >&2
	exit 2
}
have() { command -v "$1" >/dev/null 2>&1; }

refuse_token() {
	usage_error "a token must not be given on the command line, where other users and the shell history can see it. The agent asks for it, or reads it from --token-file. If it was a real token, create a new one in the dashboard."
}

# Arguments are not echoed unless they are option names: they may be a token.
parse_args() {
	while [ $# -gt 0 ]; do
		opt=$1
		value=
		inline=
		case $opt in
		--*=*)
			value=${opt#*=}
			opt=${opt%%=*}
			inline=1
			;;
		esac
		case $opt in
		--token | -token) refuse_token ;;
		--server | --ca-pin | --token-file | --download-url)
			if [ -z "$inline" ]; then
				[ $# -ge 2 ] || usage_error "$opt needs a value"
				shift
				value=$1
			fi
			[ -n "$value" ] || usage_error "$opt needs a value"
			case $value in fce_*) refuse_token ;; esac
			case $opt in
			--server) SERVER=$value ;;
			--ca-pin) CA_PIN=$value ;;
			--token-file) TOKEN_FILE=$value ;;
			--download-url)
				case $value in
				https://?*) DOWNLOAD_URL=${value%/} ;;
				*) usage_error "--download-url must start with https://" ;;
				esac
				;;
			esac
			;;
		--install-docker | --reenroll)
			[ -z "$inline" ] || usage_error "$opt takes no value"
			if [ "$opt" = --reenroll ]; then REENROLL=1; else INSTALL_DOCKER=1; fi
			;;
		--help | -h)
			usage
			exit 0
			;;
		*)
			case $1 in *fce_*) refuse_token ;; esac
			case $opt in
			-*) usage_error "unknown option $opt" ;;
			*) usage_error "unexpected argument" ;;
			esac
			;;
		esac
		shift
	done
}

check_tools() {
	missing=
	for tool in awk cat chmod cp curl grep id install mkdir mktemp mv rm sed sha256sum sleep ss stat uname; do
		have "$tool" || missing="$missing $tool"
	done
	[ -z "$missing" ] || die "these required commands are missing:$missing"
}

check_platform() {
	[ -r "$ROOT/etc/os-release" ] || die "cannot read /etc/os-release. Ubuntu 24.04 or Debian 13 is required."
	OS_ID=$(. "$ROOT/etc/os-release" && printf '%s' "${ID:-}")
	OS_VERSION=$(. "$ROOT/etc/os-release" && printf '%s' "${VERSION_ID:-}")
	OS_CODENAME=$(. "$ROOT/etc/os-release" && printf '%s' "${VERSION_CODENAME:-}")
	case $OS_ID:$OS_VERSION in
	ubuntu:24.04 | debian:13) ;;
	*) die "this system is ${OS_ID:-unknown} ${OS_VERSION:-}. Ubuntu 24.04 or Debian 13 is required." ;;
	esac
	machine=$(uname -m)
	case $machine in
	x86_64) ARCH=amd64 ;;
	aarch64 | arm64) ARCH=arm64 ;;
	*) die "the $machine architecture is not supported. amd64 or arm64 is required." ;;
	esac
	if [ ! -d "$ROOT/run/systemd/system" ] || ! have systemctl; then
		die "systemd is not running this system. The agent runs as a systemd service."
	fi
}

# env_value prints a setting of agent.env, read as the agent reads it.
env_value() {
	[ -f "$ENV_FILE" ] || return 0
	awk -v want="$1" '
		{ line = $0; sub(/^[ \t\r]+/, "", line); sub(/[ \t\r]+$/, "", line) }
		line ~ /^#/ || index(line, "=") == 0 { next }
		{
			key = substr(line, 1, index(line, "=") - 1); sub(/[ \t]+$/, "", key)
			v = substr(line, index(line, "=") + 1); sub(/^[ \t]+/, "", v)
			q = substr(v, 1, 1)
			if (length(v) >= 2 && (q == "\"" || q == "\047") && substr(v, length(v)) == q)
				v = substr(v, 2, length(v) - 2)
			if (key == want) value = v
		}
		END { print value }
	' "$ENV_FILE"
}

check_server_address() {
	bad="the server address must be host:port, for example forge.example.com:7443"
	case $SERVER in
	"["*"]:"*)
		SERVER_HOST=${SERVER%:*}
		inner=${SERVER_HOST#?}
		case ${inner%?} in
		*[!0-9A-Fa-f:.]*) usage_error "$bad" ;;
		*:*) ;;
		*) usage_error "$bad" ;;
		esac
		;;
	*:*)
		SERVER_HOST=${SERVER%:*}
		case $SERVER_HOST in '' | *[!A-Za-z0-9._-]*) usage_error "$bad" ;; esac
		;;
	*) usage_error "$bad" ;;
	esac
	SERVER_PORT=${SERVER##*:}
	case $SERVER_PORT in '' | *[!0-9]* | ??????*) usage_error "$bad" ;; esac
	if [ "$SERVER_PORT" -lt 1 ] || [ "$SERVER_PORT" -gt 65535 ]; then
		usage_error "$bad"
	fi
}

resolve_settings() {
	[ -n "$SERVER" ] || SERVER=$(env_value FORGECLOUD_SERVER)
	[ -n "$CA_PIN" ] || CA_PIN=$(env_value FORGECLOUD_CA_PIN)
	if [ -z "$SERVER" ] || [ -z "$CA_PIN" ]; then
		usage_error "--server and --ca-pin are required. Copy the install command from the dashboard."
	fi
	check_server_address
	digest=
	case $CA_PIN in sha256:*) digest=${CA_PIN#sha256:} ;; esac
	case $digest in *[!0-9a-f]*) digest= ;; esac
	[ ${#digest} -eq 64 ] || usage_error "the CA pin must be sha256: followed by 64 lower-case hex digits"
	[ -n "$DOWNLOAD_URL" ] || DOWNLOAD_URL=https://$SERVER_HOST/install
}

# The token is typed to the agent or read by it from the file. Here it is only
# checked that one of the two will work.
check_enrolment() {
	if [ -n "$REENROLL" ] || [ ! -f "$IDENTITY" ]; then
		NEEDS_ENROLMENT=1
	fi
	if [ -z "$NEEDS_ENROLMENT" ]; then
		[ -z "$TOKEN_FILE" ] ||
			warn "--token-file is not used: this server is already enrolled. Use --reenroll to replace its identity."
		old_pin=$(env_value FORGECLOUD_CA_PIN)
		if [ -n "$old_pin" ] && [ "$old_pin" != "$CA_PIN" ]; then
			warn "the CA pin differs from the recorded one. The identity is kept. If this server moved to another Control Plane, use --reenroll."
		fi
		return 0
	fi
	if [ -z "$TOKEN_FILE" ]; then
		(: <"$TTY") 2>/dev/null || die "there is no terminal to ask for the enrolment token. Use --token-file."
		return 0
	fi
	if [ ! -f "$TOKEN_FILE" ] || [ ! -s "$TOKEN_FILE" ]; then
		die "the token file $TOKEN_FILE does not exist or is empty."
	fi
	case $(stat -L -c %a "$TOKEN_FILE") in
	*00) ;;
	*) die "other users can access the token file. Run: chmod 600 '$TOKEN_FILE'" ;;
	esac
}

check_memory() {
	kib=$(awk '$1 == "MemTotal:" { print $2 }' "$ROOT/proc/meminfo") || kib=
	case $kib in '' | *[!0-9]*) die "cannot read the memory size from /proc/meminfo." ;; esac
	[ "$kib" -ge 1843200 ] ||
		die "this server has $((kib / 1024)) MiB of memory. At least 1800 MiB (a 2 GiB server) is required."
	[ "$kib" -ge 4194304 ] ||
		warn "this server has $((kib / 1024)) MiB of memory. 4 GiB is recommended to build applications on it."
}

refuse_nftables() {
	die "Docker uses the nftables firewall backend. ForgeCloud needs the iptables backend: remove \"firewall-backend\" from /etc/docker/daemon.json (or the --firewall-backend option) and restart Docker."
}

# check_docker sets DOCKER_MISSING, or checks the installed Engine.
check_docker() {
	DOCKER_MISSING=
	if ! have docker; then
		! have dockerd || die "dockerd is installed but the docker command is not. Reinstall Docker Engine."
		DOCKER_MISSING=1
		return 0
	fi
	engine=$(docker info --format '{{.ServerVersion}}' 2>/dev/null) || engine=
	[ -n "$engine" ] ||
		die "Docker does not answer on /var/run/docker.sock. Start it with 'systemctl start docker'. Rootless Docker is not supported."
	case $engine in
	28.* | 29.*) ;;
	*) die "Docker Engine $engine is not supported. Install Docker Engine 28 or 29 from Docker's repository (https://docs.docker.com/engine/install/) and run this again." ;;
	esac
	security=$(docker info --format '{{json .SecurityOptions}}') || die "cannot read Docker's security options."
	case $security in *name=rootless*) die "Docker runs rootless, which is not supported." ;; esac
	swarm=$(docker info --format '{{.Swarm.LocalNodeState}}') || die "cannot read Docker's Swarm state."
	[ "$swarm" = inactive ] ||
		die "this Docker Engine belongs to a Swarm (state: $swarm), which is not supported."
	# Engines that predate the nftables backend do not report one.
	backend=$(docker info --format '{{with .FirewallBackend}}{{.Driver}}{{end}}' 2>/dev/null) || backend=
	case $backend in
	*nftables*) refuse_nftables ;;
	'')
		if grep -qs '"firewall-backend"[[:space:]]*:[[:space:]]*"nftables"' "$ROOT/etc/docker/daemon.json"; then
			refuse_nftables
		fi
		;;
	esac
	check_docker_tcp
}

check_docker_tcp() {
	listeners=$(ss -Hltnp) || die "cannot list listening ports with ss."
	ports=$(printf '%s\n' "$listeners" | awk '/"dockerd"/ {
		for (i = 1; i <= NF; i++) if ($i ~ /:[0-9]+$/) { n = split($i, part, ":"); print part[n]; break }
	}')
	for port in $ports; do
		# Without the userland proxy, dockerd itself holds published ports.
		published=$(docker ps -q --filter "publish=$port") || published=
		[ -n "$published" ] ||
			die "Docker listens on TCP port $port, so anyone who reaches it controls this server. Remove the tcp:// host from /etc/docker/daemon.json or the Docker unit and restart Docker."
	done
}

# Ports 80 and 443 belong to ForgeCloud's proxy, which may hold them already.
check_port() {
	listeners=$(ss -Hltnp "sport = :$1") || die "cannot list listening ports with ss."
	[ -n "$listeners" ] || return 0
	if [ -z "$DOCKER_MISSING" ]; then
		managed=$(docker ps -q --filter label=forgecloud.managed=true --filter "publish=$1") || managed=
		[ -z "$managed" ] || return 0
	fi
	holder=$(printf '%s\n' "$listeners" | awk -F '"' '/users:/ { print $2; exit }')
	case $holder in
	docker-proxy | dockerd) holder="a container that ForgeCloud did not create" ;;
	esac
	die "TCP port $1 is already in use${holder:+ by $holder}. ForgeCloud needs ports 80 and 443: stop or move whatever holds it."
}

check_server_reachable() {
	# A plain HTTP request shows whether the TCP connection opens. The gateway
	# speaks TLS and closes it, which is fine.
	connected=$(curl -q -s -g -o /dev/null --noproxy '*' --connect-timeout 10 --max-time 15 \
		-w '%{time_connect}' "http://$SERVER/" 2>/dev/null) || true
	case $connected in
	*[1-9]*) ;;
	*) die "cannot open a TCP connection to $SERVER. Allow outbound TCP to port $SERVER_PORT and check that the Control Plane is running." ;;
	esac
}

check_docker_installable() {
	for tool in apt-get dpkg dpkg-query; do
		have "$tool" || die "$tool is needed to install Docker Engine."
	done
	conflicts=
	for package in docker.io podman-docker containerd runc; do
		state=$(dpkg-query -W -f='${db:Status-Status}' "$package" 2>/dev/null) || state=
		[ "$state" != installed ] || conflicts="$conflicts $package"
	done
	[ -z "$conflicts" ] ||
		die "Docker's packages conflict with these installed ones:$conflicts. Remove them first, then run this again."
}

confirm_docker_install() {
	[ -z "$INSTALL_DOCKER" ] || return 0
	(: <"$TTY") 2>/dev/null ||
		die "Docker Engine is not installed. Run again with --install-docker to install it from Docker's apt repository."
	printf "Docker Engine is not installed. Install it from Docker's official apt repository? [y/N] " >>"$TTY"
	answer=
	read -r answer <"$TTY" || true
	case $answer in
	y | Y | yes | Yes | YES) ;;
	*) die "Docker Engine is required. Nothing was changed." ;;
	esac
}

download() {
	curl -q -fsSL -g --proto '=https' --proto-redir '=https' --connect-timeout 15 --max-time 600 \
		-o "$2" "$1" || die "cannot download $1"
}

file_hash() { sha256sum "$1" | awk '{ print $1 }'; }

download_agent() {
	name=forgecloud-agent-linux-$ARCH
	say "Downloading $name from $DOWNLOAD_URL."
	download "$DOWNLOAD_URL/$name" "$WORK/agent"
	download "$DOWNLOAD_URL/$name.sha256" "$WORK/agent.sha256"
	want=$(awk 'NR == 1 { print $1 }' "$WORK/agent.sha256")
	case $want in *[!0-9a-f]*) want= ;; esac
	[ ${#want} -eq 64 ] || die "$DOWNLOAD_URL/$name.sha256 is not a SHA-256 checksum. Nothing was installed."
	[ "$(file_hash "$WORK/agent")" = "$want" ] ||
		die "the checksum of $name does not match: the download is damaged or was changed. Nothing was installed."
}

install_docker() {
	say "Installing Docker Engine from Docker's apt repository."
	export DEBIAN_FRONTEND=noninteractive
	apt-get update
	apt-get install -y --no-remove ca-certificates curl
	sources=$ROOT/etc/apt/sources.list.d
	if [ ! -e "$sources/docker.sources" ] && [ ! -e "$sources/docker.list" ]; then
		download "https://download.docker.com/linux/$OS_ID/gpg" "$WORK/docker.asc"
		install -d -m 0755 "$ROOT/etc/apt/keyrings"
		install -m 0644 "$WORK/docker.asc" "$ROOT/etc/apt/keyrings/docker.asc"
		cat >"$WORK/docker.sources" <<EOF
Types: deb
URIs: https://download.docker.com/linux/$OS_ID
Suites: $OS_CODENAME
Components: stable
Architectures: $(dpkg --print-architecture)
Signed-By: /etc/apt/keyrings/docker.asc
EOF
		install -m 0644 "$WORK/docker.sources" "$sources/docker.sources"
		apt-get update
	fi
	# Pinned to a supported major version. --no-remove protects other packages.
	apt-get install -y --no-remove 'docker-ce=5:29.*' 'docker-ce-cli=5:29.*' containerd.io
	systemctl enable --now docker
}

# write_file path mode replaces path atomically with standard input.
write_file() {
	new_file=$(mktemp "$1.XXXXXX")
	cat >"$new_file"
	chmod "$2" "$new_file"
	mv -f "$new_file" "$1"
}

write_policy() {
	write_file "$POLICY_FILE" 0600 <<'POLICY'
{
  "max_memory_mb": 0,
  "max_cpu_millis": 0,
  "max_build_seconds": 1200,
  "allowed_git_hosts": [],
  "application_dns": ["1.1.1.1", "9.9.9.9"]
}
POLICY
}

# Other lines of agent.env are kept, such as a changed log level.
write_env() {
	{
		if [ -f "$ENV_FILE" ]; then
			awk '{ key = $0; sub(/^[ \t]+/, "", key); sub(/[ \t]*=.*/, "", key) }
				key != "FORGECLOUD_SERVER" && key != "FORGECLOUD_CA_PIN"' "$ENV_FILE"
		else
			printf 'FORGECLOUD_LOG_LEVEL=info\n'
		fi
		printf 'FORGECLOUD_SERVER=%s\nFORGECLOUD_CA_PIN=%s\n' "$SERVER" "$CA_PIN"
	} | write_file "$ENV_FILE" 0600
}

# The same as deploy/install/forgecloud-agent.service, which a test checks.
write_unit() {
	write_file "$UNIT_FILE" 0644 <<'UNIT'
[Unit]
Description=ForgeCloud agent
After=network-online.target docker.service
Wants=network-online.target docker.service

[Service]
Type=exec
ExecStart=/usr/local/bin/forgecloud-agent run
Restart=always
RestartSec=5
# 78: the Control Plane refuses this server's identity. Restarting cannot help
# until the server is enrolled again.
RestartPreventExitStatus=78
UMask=0077
NoNewPrivileges=true
ProtectSystem=strict
StateDirectory=forgecloud-agent
StateDirectoryMode=0700
RuntimeDirectory=forgecloud-agent
RuntimeDirectoryMode=0700
# iptables locks this file. It must exist before the sandbox of the agent is
# set up, and "+"
# runs touch with full privileges to create it.
ExecStartPre=+/usr/bin/touch /run/xtables.lock
# "-": the file may be missing while systemd sets up the sandbox of
# ExecStartPre itself, which happens after every boot.
ReadWritePaths=-/run/xtables.lock
ProtectHome=true
PrivateTmp=true

[Install]
WantedBy=multi-user.target
UNIT
}

# The same as deploy/images/apparmor/forgecloud-buildkit, which a test checks.
# Without it, a host that restricts user namespaces cannot build.
install_apparmor() {
	if ! have apparmor_parser; then
		warn "apparmor_parser is missing, so the build profile is not loaded."
		return 0
	fi
	[ -d "$ROOT/etc/apparmor.d" ] || install -d -m 0755 "$ROOT/etc/apparmor.d"
	write_file "$APPARMOR_FILE" 0644 <<'PROFILE'
# AppArmor profile of the builder container on hosts that restrict unprivileged
# user namespaces, such as Ubuntu 24.04. It confines nothing more than
# "unconfined" does and grants one thing: creating user namespaces. The
# restriction stays in force for everything else on the host.
#
# Load it with: apparmor_parser -r /etc/apparmor.d/forgecloud-buildkit
abi <abi/4.0>,
include <tunables/global>

profile forgecloud-buildkit flags=(unconfined) {
  userns,
}
PROFILE
	apparmor_parser -r "$APPARMOR_FILE" ||
		warn "cannot load $APPARMOR_FILE, so builds may fail on this server."
}

backup() {
	if [ -f "$1" ]; then
		cp -p "$1" "$WORK/$2.bak"
	fi
}

restore() {
	if [ -f "$WORK/$2.bak" ]; then
		cp -p "$WORK/$2.bak" "$1.new"
		mv -f "$1.new" "$1"
	fi
}

install_files() {
	[ -d "$ROOT/usr/local/bin" ] || install -d -m 0755 "$ROOT/usr/local/bin"
	install -m 0755 "$WORK/agent" "$BINARY.new"
	NEW_VERSION=$("$BINARY.new" version) || die "the downloaded agent does not run on this server."

	# Existing directories get the right mode too.
	install -d -m 0700 "$CONFIG_DIR" "$STATE_DIR" "$STATE_DIR/identity" "$STATE_DIR/jobs" "$STATE_DIR/work"

	if [ -f "$BINARY" ] && [ "$(file_hash "$BINARY")" != "$(file_hash "$BINARY.new")" ]; then
		cp -p "$BINARY" "$BINARY.previous.new"
		mv -f "$BINARY.previous.new" "$BINARY.previous"
		UPGRADE=1
	fi
	mv -f "$BINARY.new" "$BINARY"

	[ -e "$POLICY_FILE" ] || write_policy
	chmod 0600 "$POLICY_FILE"
	backup "$ENV_FILE" env
	write_env
	backup "$UNIT_FILE" unit
	write_unit
	install_apparmor
}

# restore_previous puts an upgraded installation back. A new identity belongs to
# the new settings, so after an enrolment those stay.
restore_previous() {
	cp -p "$BINARY.previous" "$BINARY.new"
	mv -f "$BINARY.new" "$BINARY"
	restore "$UNIT_FILE" unit
	[ -n "$ENROLLED" ] || restore "$ENV_FILE" env
}

enrol() {
	[ -n "$NEEDS_ENROLMENT" ] || return 0
	say "Enrolling with $SERVER."
	set -- enroll --server "$SERVER" --ca-pin "$CA_PIN"
	[ -z "$TOKEN_FILE" ] || set -- "$@" --token-file "$TOKEN_FILE"
	[ -z "$REENROLL" ] || set -- "$@" --force
	if ! "$BINARY" "$@"; then
		if [ -n "$UPGRADE" ]; then
			restore_previous
		elif [ -f "$IDENTITY" ]; then
			restore "$ENV_FILE" env
		fi
		die "enrolment failed. Fix the reason above, create a new token in the dashboard if needed, and run this again."
	fi
	ENROLLED=1
}

# restart_agent starts the installed version without an earlier status, so that
# only this process can report the connection.
restart_agent() {
	systemctl stop "$UNIT" >/dev/null 2>&1 || true
	systemctl reset-failed "$UNIT" >/dev/null 2>&1 || true
	rm -f "$STATUS_FILE"
	systemctl restart "$UNIT"
}

# wait_connected waits up to 60 s and leaves the last reported state in STATE.
wait_connected() {
	waited=0
	while :; do
		STATE=
		if [ -f "$STATUS_FILE" ]; then
			STATE=$(sed -n 's/.*"state"[[:space:]]*:[[:space:]]*"\([a-z_]*\)".*/\1/p' "$STATUS_FILE")
		fi
		case $STATE in
		connected) return 0 ;;
		enrolment_required) return 1 ;;
		esac
		[ "$waited" -lt 60 ] || return 1
		sleep 1
		waited=$((waited + 1))
	done
}

start_agent() {
	say "Starting $UNIT and waiting for it to connect."
	systemctl daemon-reload
	systemctl enable "$UNIT" >/dev/null 2>&1 || die "cannot enable $UNIT."
	STATE=
	if restart_agent && wait_connected; then
		say "forgecloud-agent $NEW_VERSION is installed and connected to $SERVER."
		return 0
	fi
	case $STATE in
	enrolment_required) reason="the Control Plane refuses its identity: create a new token in the dashboard and run this with --reenroll" ;;
	*) reason="it did not connect to $SERVER within 60 s: see 'journalctl -u forgecloud-agent', and check the system clock and outbound TCP $SERVER_PORT" ;;
	esac
	[ -n "$UPGRADE" ] || die "the agent is installed, but $reason."

	warn "the new version failed, restoring the previous one."
	restore_previous
	systemctl daemon-reload
	if restart_agent && wait_connected; then
		die "the upgrade to $NEW_VERSION failed and the previous version is connected again. The new one failed because $reason."
	fi
	die "the upgrade to $NEW_VERSION failed, and the previous version, now restored, has not connected either: $reason."
}

cleanup() {
	rm -rf "$WORK"
	rm -f "$BINARY.new" "$BINARY.previous.new"
}

main() {
	parse_args "$@"
	check_tools
	[ "$(id -u)" = 0 ] || die "this installer must run as root, for example with sudo."
	check_platform
	resolve_settings
	check_enrolment
	check_memory
	check_docker
	check_port 80
	check_port 443
	check_server_reachable
	if [ -n "$DOCKER_MISSING" ]; then
		check_docker_installable
		confirm_docker_install
	fi

	# Nothing has been changed until here.
	trap cleanup EXIT
	trap 'exit 129' HUP
	trap 'exit 130' INT
	trap 'exit 143' TERM
	WORK=$(mktemp -d)
	download_agent
	if [ -n "$DOCKER_MISSING" ]; then
		install_docker
		check_docker
		[ -z "$DOCKER_MISSING" ] || die "Docker is still not installed."
	fi
	install_files
	enrol
	start_agent
}

# Run only once the whole script has been read.
main "$@"

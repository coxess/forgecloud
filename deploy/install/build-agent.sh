#!/bin/sh
# Builds the agent downloads that the Control Plane serves under /install/:
# forgecloud-agent-linux-<arch> and its .sha256, for amd64 and arm64.
#
#   sh deploy/install/build-agent.sh <output directory> [version]
#
# The version defaults to git describe. GO names the go command.
set -eu
umask 022

usage() {
	echo "usage: sh deploy/install/build-agent.sh <output directory> [version]" >&2
	exit 2
}
if [ $# -lt 1 ] || [ $# -gt 2 ] || [ -z "$1" ]; then
	usage
fi

repo=$(CDPATH='' cd -- "$(dirname -- "$0")/../.." && pwd)
version=${2:-$(git -C "$repo" describe --tags --always --dirty)}
# It becomes part of the linker flags, so it must be one plain word.
case $version in
'' | *[!A-Za-z0-9._+-]*)
	echo "build-agent.sh: invalid version \"$version\"" >&2
	exit 2
	;;
esac

mkdir -p -- "$1"
out=$(CDPATH='' cd -- "$1" && pwd)
# Built beside the destination, so that a failed build leaves the old files.
work=$(mktemp -d "$out/.build.XXXXXX")
trap 'rm -rf "$work"' EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM

cd "$repo"
for arch in amd64 arm64; do
	name=forgecloud-agent-linux-$arch
	echo "Building $name $version"
	CGO_ENABLED=0 GOOS=linux GOARCH=$arch "${GO:-go}" build -trimpath \
		-ldflags "-s -w -X github.com/coxess/forgecloud/internal/shared/version.Version=$version" \
		-o "$work/$name" ./cmd/forgecloud-agent
	(cd "$work" && sha256sum "$name" >"$name.sha256")
	chmod 0755 "$work/$name"
	chmod 0644 "$work/$name.sha256"
done
for arch in amd64 arm64; do
	name=forgecloud-agent-linux-$arch
	mv -f "$work/$name" "$work/$name.sha256" "$out/"
done

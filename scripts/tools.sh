#!/bin/sh
# Downloads the pinned code generators that are not Go tools into .tools/.
# The Go generators are pinned as tools in go.mod.
set -eu
cd "$(dirname "$0")/.."

PROTOC_VERSION=36.2
SQLC_VERSION=1.31.1

case "$(uname -s)-$(uname -m)" in
Linux-x86_64)
	protoc_arch=linux-x86_64
	sqlc_arch=linux_amd64
	protoc_sha=121f6c7afe1d4d0e3ea6aab9432038599250134cbf4474cb1167d2c7decd4278
	sqlc_sha=497ae4fcdfa64c5b0c311ffe4c2bd991e43991e82e5367792ed78bc2dca27354
	;;
Linux-aarch64 | Linux-arm64)
	protoc_arch=linux-aarch_64
	sqlc_arch=linux_arm64
	protoc_sha=8b8f18bd2b30346efbc698dd5a73dd7c805f3ef8380f6dfc95c768f3f1852f6a
	sqlc_sha=b7cae247740d0c51a1e657479e5b2d21e6fef428f596682a01bc55bf4ab8a23d
	;;
*)
	echo "unsupported platform: $(uname -s) $(uname -m)" >&2
	exit 1
	;;
esac

fetch() { # url file sha256
	curl -fsSL -o "$2" "$1"
	echo "$3  $2" | sha256sum -c - >/dev/null
}

mkdir -p .tools/bin .tools/protoc
fetch "https://github.com/protocolbuffers/protobuf/releases/download/v$PROTOC_VERSION/protoc-$PROTOC_VERSION-$protoc_arch.zip" .tools/protoc.zip "$protoc_sha"
if command -v unzip >/dev/null; then
	unzip -oq .tools/protoc.zip -d .tools/protoc
else
	python3 -m zipfile -e .tools/protoc.zip .tools/protoc
fi
chmod +x .tools/protoc/bin/protoc
ln -sf ../protoc/bin/protoc .tools/bin/protoc

fetch "https://downloads.sqlc.dev/sqlc_${SQLC_VERSION}_${sqlc_arch}.tar.gz" .tools/sqlc.tgz "$sqlc_sha"
tar -xzf .tools/sqlc.tgz -C .tools/bin sqlc

.tools/bin/protoc --version
.tools/bin/sqlc version

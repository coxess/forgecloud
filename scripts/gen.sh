#!/bin/sh
# Regenerates all committed code. CI fails if this changes anything.
set -eu
cd "$(dirname "$0")/.."

if [ ! -x .tools/bin/protoc ] || [ ! -x .tools/bin/sqlc ]; then
	echo "generators missing, run scripts/tools.sh" >&2
	exit 1
fi

protoc_gen_go=$(go tool -n protoc-gen-go)
protoc_gen_go_grpc=$(go tool -n protoc-gen-go-grpc)
.tools/bin/protoc -I proto -I .tools/protoc/include \
	--plugin=protoc-gen-go="$protoc_gen_go" \
	--plugin=protoc-gen-go-grpc="$protoc_gen_go_grpc" \
	--go_out=. --go_opt=module=github.com/coxess/forgecloud \
	--go-grpc_out=. --go-grpc_opt=module=github.com/coxess/forgecloud \
	agent/v1/agent.proto

go tool oapi-codegen -config api/oapi-codegen.yaml api/openapi.yaml

.tools/bin/sqlc generate -f db/sqlc.yaml

if [ -d web/node_modules ]; then
	(cd web && bun run gen:api)
else
	echo "web/node_modules missing, dashboard types not regenerated" >&2
fi

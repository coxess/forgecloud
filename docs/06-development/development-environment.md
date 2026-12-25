# Development environment

## Requirements

Linux, or a Linux virtual machine on macOS or Windows. The agent depends on Linux networking, and Docker Desktop hides the behaviour being developed.

| Tool | Version | Needed for |
|---|---|---|
| Go | `go.mod` | Everything in Go |
| PostgreSQL | 18 | Running the server, SQL store tests |
| Bun | `web/package.json` (`packageManager`) | Dashboard |
| Node | 22 or later | Dashboard |
| Docker Engine | 28 or 29 | A managed server |
| Task | Any recent | Optional, every task is a thin wrapper |

Code generators run as Go tools pinned in `go.mod`, except `protoc` and `sqlc`, which `scripts/tools.sh` downloads into `.tools/`.

On a host without a C compiler, prefix Go commands with `CGO_ENABLED=0`. The race detector needs a C compiler, so CI is where `go test -race` runs.

## Commands

| Command | Without Task | Action |
|---|---|---|
| `task setup` | `sh scripts/dev-setup.sh` | Development key, CA, agent downloads, dashboard packages and `.env` |
| `task dev` | `sh scripts/dev.sh` | Migrate, then run the server and dashboard |
| `task tools` | `sh scripts/tools.sh` | Download the pinned generators |
| `task gen` | `sh scripts/gen.sh` | Generate protobuf, OpenAPI, SQL and dashboard types |
| `task check` | See `Taskfile.yml` | Formatting, `go vet`, Go tests, dashboard type check, lint and tests |
| `task test:integration` | `go test -count=1 ./...` with `FORGECLOUD_TEST_DATABASE_URL` | Includes the PostgreSQL tests |
| `task build` | See `Taskfile.yml` | Static binaries in `bin/` |

Run `bun install --frozen-lockfile` in `web/` once before the dashboard commands.

### Setup and dev

Run `task setup` once, then `task dev`. Neither starts PostgreSQL. `task dev` takes the connection URL from `FORGECLOUD_DATABASE_URL`, else from `.tools/test-database-url`, else from `.tools/dev/database-url` as written by an earlier run, and applies the migrations to that database. Both scripts need `go` and `bun` on `PATH`, and `GO` can name another go command.

`task setup` keeps an existing key, CA and `.env`. Settings in `.env` override the same variables in the shell, so edit the file to change them. The dashboard reloads on change. The server does not, so restart `task dev` after changing Go code. For the first administrator, run `go run ./cmd/forgecloud-server admin create-bootstrap-token` with `FORGECLOUD_DATABASE_URL_FILE=$PWD/.tools/dev/database-url` and open `http://localhost:3000/setup`.

Planned but not provided yet: `task agent:vm` (disposable VM with an enrolled agent) and `task test:e2e`.

## Tests

`go test ./...` needs no database or Docker. Tests of the SQL stores are skipped unless `FORGECLOUD_TEST_DATABASE_URL` points at a PostgreSQL 18 server whose user may create databases.

On Android, run `scripts/termux-postgres.sh` in Termux itself, never inside proot. It starts a private server on `127.0.0.1:5433` and writes the URL to `.tools/test-database-url`:

```bash
FORGECLOUD_TEST_DATABASE_URL="$(cat .tools/test-database-url)" go test -count=1 ./...
```

The dashboard is tested with `bun run test`, and after `bun run build` with `bun run smoke`, which uses a mock API.

## Run the dashboard against the mock API

No database or server is needed. In two terminals, in `web/`:

```bash
bun run mock   # API on 127.0.0.1:8080
bun run dev    # dashboard on http://localhost:3000
```

The mock's sign-in values are at the top of `web/mock/server.ts`.

## Run the Control Plane

`task setup` and `task dev` do this. The same steps by hand need PostgreSQL 18. From the repository root:

```bash
umask 077
mkdir -p .tools/dev
printf '1:%s\n' "$(head -c 32 /dev/urandom | base64)" > .tools/dev/master.key
printf '%s\n' 'postgres://user:password@127.0.0.1:5432/forgecloud?sslmode=disable' > .tools/dev/database-url

export FORGECLOUD_PUBLIC_URL=http://localhost:3000
export FORGECLOUD_DEV_MODE=true
export FORGECLOUD_DATABASE_URL_FILE=$PWD/.tools/dev/database-url
export FORGECLOUD_MASTER_KEY_FILE=$PWD/.tools/dev/master.key
export FORGECLOUD_CA_DIR=$PWD/.tools/dev/ca
export FORGECLOUD_INSTALL_DIR=$PWD/.tools/dev/install

sh deploy/install/build-agent.sh "$FORGECLOUD_INSTALL_DIR"
cp deploy/install/agent.sh "$FORGECLOUD_INSTALL_DIR/"

go run ./cmd/forgecloud-server admin create-ca   # once
go run ./cmd/forgecloud-server migrate
go run ./cmd/forgecloud-server admin create-bootstrap-token
go run ./cmd/forgecloud-server serve
```

Then run `bun run dev` in `web/` and open `http://localhost:3000/setup`. Secret files must not be readable by group or others, or the server refuses them.

## Topology

The server, database and dashboard run on the workstation. The agent runs in a VM, never directly on the workstation, because later phases change firewall rules and control Docker as root. Multipass or Lima both work. A second VM is needed only to test several servers.

The installer downloads the agent over HTTPS, so a VM cannot use the install command against the plain HTTP setup above. Copy the agent binary into the VM and run `forgecloud-agent enroll` and `run` directly, with the token and CA pin the dashboard shows. The gateway certificate names the host of `FORGECLOUD_PUBLIC_URL`, here `localhost`, so forward the port into the VM (for example `ssh -R 7443:127.0.0.1:7443`) and use `--server localhost:7443`.

Planned for routing work: local certificates from Caddy's internal CA, `*.localhost` names for the dashboard and test domains in the VM's hosts file. Development never contacts a production certificate authority.

## Configuration

### Server

| Variable | Meaning | Default |
|---|---|---|
| `FORGECLOUD_PUBLIC_URL` | Dashboard URL | Required |
| `FORGECLOUD_DATABASE_URL_FILE` | File with the connection string | Required |
| `FORGECLOUD_MASTER_KEY_FILE` | Key file | Required |
| `FORGECLOUD_CA_DIR` | Internal CA files | Required |
| `FORGECLOUD_HTTP_ADDR` | API listener | `127.0.0.1:8080` |
| `FORGECLOUD_AGENT_ADDR` | gRPC listener | `:7443` |
| `FORGECLOUD_METRICS_ADDR` | Metrics listener | `127.0.0.1:9090` |
| `FORGECLOUD_ACME_EMAIL` | Contact address servers give certificate authorities | empty |
| `FORGECLOUD_LOG_LEVEL` | Log level | `info` |
| `FORGECLOUD_DEV_MODE` | Allows HTTP on localhost | `false` |
| `FORGECLOUD_TRUSTED_PROXIES` | Comma separated addresses or CIDR ranges whose `X-Forwarded-For` is believed, or `none` | `127.0.0.0/8,::1/128` |
| `FORGECLOUD_INSTALL_DIR` | `agent.sh` and the agent binaries served under `/install/` | `/usr/local/share/forgecloud/install` |

`serve` reads all of these. `migrate` needs the database URL file, `admin create-ca` the master key and CA directory, and `admin create-bootstrap-token` the database URL file. The key file holds one `<id>:<base64 of 32 bytes>` per line, and the highest ID encrypts new values.

`FORGECLOUD_DNS_RESOLVERS` lists the DNS servers of the domain checks, as IP addresses with an optional port, separated by commas. Without it the system resolver is used. `OTEL_EXPORTER_OTLP_ENDPOINT` (tracing) is planned and currently ignored.

In the production Compose network the listeners bind to the container's interface and are not published, except for port 7443.

### Agent

Read from `/etc/forgecloud-agent/agent.env`. The process environment overrides the file.

| Variable | Meaning | Default |
|---|---|---|
| `FORGECLOUD_SERVER` | Gateway as `host:port` | Written by `enroll` |
| `FORGECLOUD_CA_PIN` | `sha256:` pin of the CA | Written by `enroll` |
| `FORGECLOUD_LOG_LEVEL` | Log level | `info` |

### Dashboard and tools

| Variable | Meaning | Default |
|---|---|---|
| `FORGECLOUD_API_URL` | Where Next.js proxies `/api`, fixed at build time | `http://127.0.0.1:8080` |
| `PORT`, `HOSTNAME` | Listener of `bun run start` | Next.js defaults |
| `MOCK_PORT` | Mock API port | `8080` |
| `MOCK_CONNECT_AFTER_MS` | Delay before a mock server comes online | `20000` |
| `FORGECLOUD_TEST_DATABASE_URL` | Enables the PostgreSQL tests | Unset |

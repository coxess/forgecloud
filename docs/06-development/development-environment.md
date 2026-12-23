# Development environment

## Requirements

Linux, or a Linux virtual machine on macOS or Windows. The agent depends on Linux networking, and Docker Desktop hides the behaviour being developed.

Go and Node versions are pinned in the repository. Docker Engine and Task are also needed. Code generators run as Go tools pinned in `go.mod`.

## Commands to provide in Phase 0

| Command | Action |
|---|---|
| `task setup` | Create a development master key, CA and `.env` |
| `task dev` | Start PostgreSQL, server and dashboard with reload |
| `task agent:vm` | Create a disposable VM and enrol an agent |
| `task gen` | Generate protobuf, OpenAPI and SQL code |
| `task check` | Everything CI runs except end-to-end tests |
| `task test:integration`, `task test:e2e` | Slower suites |

## Topology

The server, database and dashboard run on the workstation. The agent runs in a VM, never directly on the workstation, because it changes firewall rules and controls Docker as root. Multipass or Lima both work. A second VM is needed only to test several servers.

Local certificates come from Caddy's internal CA. `*.localhost` names cover the dashboard, and test domains for the VM go in the hosts file. Development never contacts a production certificate authority.

## Configuration

| Variable | Meaning | Default |
|---|---|---|
| `FORGECLOUD_PUBLIC_URL` | Dashboard URL | Required |
| `FORGECLOUD_DATABASE_URL_FILE` | File with the connection string | Required |
| `FORGECLOUD_MASTER_KEY_FILE` | Key file | Required |
| `FORGECLOUD_CA_DIR` | Internal CA files | Required |
| `FORGECLOUD_HTTP_ADDR` | API listener | `127.0.0.1:8080` |
| `FORGECLOUD_AGENT_ADDR` | gRPC listener | `:7443` |
| `FORGECLOUD_METRICS_ADDR` | Metrics listener | `127.0.0.1:9090` |
| `FORGECLOUD_DNS_RESOLVERS` | Resolvers for domain checks | System |
| `FORGECLOUD_LOG_LEVEL` | Log level | `info` |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | Enables tracing | Unset |
| `FORGECLOUD_DEV_MODE` | Allows HTTP on localhost | `false` |

In the production Compose network the listeners bind to the container's interface and are not published, except for port 7443.

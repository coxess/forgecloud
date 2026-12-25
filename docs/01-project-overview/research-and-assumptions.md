# Research and assumptions

Checked on 2026-12-23 against package registries and official documentation. Recheck versions when Phase 0 starts, then let lock files and image digests be authoritative.

## Version baseline

| Component | Checked version | Use |
|---|---|---|
| Go | 1.27.5 | Server and agent |
| PostgreSQL | 18.7 | Database. 19.0 exists, but 18 has had more patch releases |
| `github.com/moby/moby/client` | v0.6.4 | Docker Engine client |
| `github.com/moby/moby/api` | v1.57.1 | Docker API types |
| `google.golang.org/grpc` | v1.86.0 | Agent transport |
| `github.com/jackc/pgx/v5` | v5.13.0 | PostgreSQL driver |
| sqlc | v1.31.1 | Typed SQL generation |
| `github.com/pressly/goose/v3` | v3.30.2 | Migrations |
| `github.com/oapi-codegen/oapi-codegen/v2` | v2.9.0 | HTTP types and handlers |
| `github.com/coder/websocket` | v1.8.17 | Browser streams |
| `github.com/prometheus/client_golang` | v1.25.0 | Metrics endpoint |
| `go.opentelemetry.io/otel` | v1.48.0 | Optional tracing |
| testcontainers-go | v0.45.0 | Integration tests |
| BuildKit | v0.35.2 | Builder image |
| Caddy | v2.11.9 | Reverse proxy |
| Next.js, React | 16.5.3, 19.3.1 | Dashboard |
| Tailwind CSS, TanStack Query | 4.3.5, 5.108.9 | Dashboard |
| TypeScript | 7.1.2, plus 6.0.2 | `bun run typecheck` uses 7.1.2. The package named `typescript` is the `@typescript/typescript6` compatibility package, which ESLint and `next build` resolve |

## Findings that shaped the design

| Finding | Consequence | Source |
|---|---|---|
| `github.com/docker/docker` is deprecated from Docker v29. Supported modules are `moby/moby/client` and `moby/moby/api` | Import only those two. A lint rule blocks the old path | [Moby README](https://github.com/moby/moby#go-modules) |
| `client.New` is the constructor. `NewClientWithOpts` is deprecated and API negotiation is on by default | Use `client.New` | [client package](https://pkg.go.dev/github.com/moby/moby/client) |
| The client module is still v0.x | Wrap it in one agent package so API changes stay local | Same |
| Access to the Docker API is equivalent to root on the host | The agent is treated as root software | Same |
| Docker's nftables support is experimental and has no `DOCKER-USER` chain | The MVP requires Docker's iptables backend | [nftables](https://docs.docker.com/engine/network/firewall-nftables/) |
| Published container ports are diverted before ufw's rules | Application ports are never published | [Packet filtering](https://docs.docker.com/engine/network/packet-filtering-firewalls/) |
| Rootless BuildKit in Docker needs relaxed seccomp, AppArmor and system path settings. Ubuntu may also restrict unprivileged user namespaces | Builder isolation is spike S-1 | [BuildKit rootless](https://github.com/moby/buildkit/blob/master/docs/rootless.md) |
| Caddy `POST /load` replaces the whole configuration and keeps the old one on failure | Send complete snapshots, never patches | [Caddy API](https://caddyserver.com/docs/api) |
| The admin address in Caddy's configuration takes precedence over its default | Every snapshot must repeat the Unix socket admin setting | Same |
| Certificates need persistent Caddy storage and are subject to CA rate limits | Persist `/data`, use a staging CA in tests | [Automatic HTTPS](https://caddyserver.com/docs/automatic-https) |
| PostgreSQL 18 provides `uuidv7()` | Time-ordered IDs without a dependency | [UUID functions](https://www.postgresql.org/docs/18/functions-uuid.html) |
| Go provides `http.CrossOriginProtection` and `os.Root` | CSRF defence and path confinement from the standard library | [net/http](https://pkg.go.dev/net/http), [os](https://pkg.go.dev/os) |

## Assumptions

| ID | Assumption | If wrong |
|---|---|---|
| A-1 | One installation serves one organisation whose members are known | Add organisations and dedicated servers per tenant |
| A-2 | Managed servers can reach the Control Plane on TCP 7443 | Add transport over 443 with TLS passthrough |
| A-3 | Servers have public addresses and ports 80 and 443 free | DNS challenge support is needed |
| A-4 | Servers have the CPU and memory to build their own applications | Move dedicated builders forward |
| A-5 | Supported hosts are Ubuntu 24.04 and Debian 13, amd64 and arm64, Docker Engine 28 or 29 | Extend the test matrix before claiming support |
| A-6 | Applications speak HTTP on one port | TCP routing is a separate feature |

## Phase 0 spikes

Each needs a recorded result before dependent work starts. S-1 and S-2 need a Linux host with Docker.

| ID | Question | Pass condition | Fallback |
|---|---|---|---|
| S-1 | Does the rootless builder in [build-engine](../02-architecture/build-engine.md) work on every host in A-5? | Sample builds pass without `--privileged` and without disabling the namespace restriction host-wide | Scoped AppArmor profile, then a documented host-wide sysctl, then dedicated builders |
| S-2 | Do the egress rules block private and metadata addresses for fetch and build? | Probe container reaches a public Git host and none of the denied ranges, including the host itself | Require provider firewall rules and document the reduced protection |
| S-3 | Does a Caddy reload keep in-flight requests during a switch? | No failed requests under steady load | Lengthen the drain period |
| S-4 | Does the gRPC stream recover from drops, half-open connections and idle NAT? | Reconnects within 60 s in every case | Tune keepalive |

Results so far: [S-1](../10-spikes/S-1-rootless-build.md) and [S-2](../10-spikes/S-2-egress.md) passed on Ubuntu 24.04, amd64 and arm64, with Docker 28. Debian 13 and Docker 29 have not been tried. S-3 [failed as designed](../10-spikes/S-3-caddy-reload.md), and its fallback would not have helped. [ADR-011](../02-architecture/architecture-decisions.md#adr-011-deployments-do-not-reload-caddy) proposes switching through an upstream file, which passed with Caddy and has not been tried with Docker. S-4 [failed with the first timings](../10-spikes/S-4-grpc-reconnect.md), and lowering the maximum backoff to 15 s passed every scenario it was tried on.

## Questions for the project owner

None block Phase 0.

1. Which open-source licence? This must be settled before the first public release.
2. Is it acceptable that the Control Plane needs its own small host? The design assumes yes.
3. Are GitHub, GitLab and Gitea tokens over HTTPS enough at launch? The design assumes yes.

# Architecture decisions

All decisions have the status **proposed** until the blueprint is reviewed. Change one by adding a new record that supersedes it.

## ADR-001: Modular monolith for the Control Plane

**Decision.** One Go binary with enforced package boundaries.

**Why.** A deployment touches applications, jobs and audit records together, and one database transaction keeps them consistent. Separate services would add networking and partial failure without a scaling need at 20 servers.

**Cost.** One process is one failure domain. This is acceptable because applications do not depend on it.

## ADR-002: Agents use gRPC with mTLS

**Decision.** The agent opens a bidirectional gRPC stream over mutual TLS on port 7443, served directly by the Go process.

| Option | For | Against |
|---|---|---|
| HTTPS polling | Simplest, passes every proxy | Delay or constant traffic, and logs need another channel |
| WebSocket with mTLS | Firewall friendly on 443 | Framing, typed messages, correlation and per-stream flow control must be built |
| gRPC with mTLS | Generated types, deadlines, separate flow control for logs | Code generation, harder to inspect, awkward behind HTTP proxies |

mTLS is an authentication layer, not an alternative to the other three. It is combined with gRPC because it binds each connection to a server identity without a reusable bearer secret.

**Cost.** Port 7443 must be reachable, and no TLS-terminating proxy may sit in front of it. The browser uses WebSocket instead, where gRPC streaming is poorly supported.

## ADR-003: Build on the target server

**Decision.** The agent builds images on the server that will run them.

| Option | For | Against |
|---|---|---|
| Target server | No registry or image transfer, native architecture | Competes with applications, runs untrusted builds beside them |
| Control Plane host | Central cache | Puts untrusted code beside the master key |
| Dedicated builder | Best isolation | Needs a registry, more hosts and credentials |

**Cost.** Small servers can struggle. Resource limits help, and a dedicated builder is the first planned extension. The deployment message separates image source from rollout to allow it.

## ADR-004: PostgreSQL is the job queue, and Redis is deferred

**Decision.** Jobs live in a PostgreSQL table. Redis is not part of the MVP. **This departs from the preferred stack.**

**Why.** Creating a deployment and its job in one transaction removes the case where one exists without the other. With Redis that needs an outbox. Dispatch is to a specific connected agent, which generic worker queues do not model. With one server process, caching, rate limits and fan-out fit in memory.

**Cost.** Rate limit counters reset on restart. **Revisit when** a second server replica is needed.

River was considered as a PostgreSQL queue library. It runs worker functions in-process, whereas these jobs run on remote agents, so its main features would go unused.

## ADR-005: Typed jobs and full route snapshots

**Decision.** Application operations are durable imperative jobs. Routes are a declarative snapshot that converges.

**Why.** Deployments have a beginning, an end, logs and an owner, which suits a job. Routes have only a correct current value, so sending all of it avoids ordering bugs. Full reconciliation of everything would amount to building an orchestrator.

## ADR-006: One Caddy per server

**Decision.** Caddy runs on each managed server and is configured through a Unix socket.

**Why.** Traffic goes directly to the server, so the Control Plane is neither a bottleneck nor a point of failure.

**Cost.** An application on several servers would need another load-balancing layer.

## ADR-007: One organisation per installation

**Decision.** No organisation table. Access is by instance role and project membership.

**Why.** It matches the audience. Mutually hostile tenants on shared Docker hosts would need stronger isolation than containers, so offering tenancy in the data model alone would mislead.

## ADR-008: Installation by command, without stored SSH credentials

**Decision.** The administrator logs in over their own SSH session and runs a one-time command. ForgeCloud does not ask for SSH keys.

**Why.** Holding root SSH credentials for every server would be the most valuable target in the system, and is needed only once per server.

**Cost.** One manual step. A future assisted install must follow the rules in [security architecture](../05-security/security-architecture.md#ssh-keys).

## ADR-009: Standard library first in Go

**Decision.** `net/http` routing, `log/slog` and environment configuration parsed by a small internal package. Third-party packages are used where they replace substantial or security-sensitive work: gRPC, pgx, the Moby client and WebSocket.

**Why.** Current `net/http` patterns handle methods and path parameters, and oapi-codegen can target it.

## ADR-010: Opaque server-side sessions

**Decision.** Random session tokens in a cookie, stored hashed in PostgreSQL. No JWT.

**Why.** Sessions can be revoked immediately. There is one API server, so stateless verification brings no benefit.

## ADR-011: Deployments do not reload Caddy

**Status.** Proposed, from [spike S-3](../10-spikes/S-3-caddy-reload.md). It must be checked on a host with Docker before Phase 2 relies on it.

**Decision.** Caddy routes each application to a stable network alias on the project's ingress network, with upstream keep-alive off. A deployment switches traffic by giving the verified new container that alias and then stopping the old one. Caddy is loaded only when domains or ports change. This replaces the earlier switch step, which loaded a new configuration for every deployment.

**Why.** A load fails some requests every time, closes WebSockets and can leave a busy HTTP/2 connection on the old configuration with no time limit, answering 502 once the old container is gone.

**Alternatives.** A longer drain or a `grace_period` does not close the stuck connection. Turning off HTTP/2 costs every visitor performance and still cuts connections. A DNS server inside the agent would make running applications depend on the agent.

**Cost.** During the handover both versions can receive requests. Each proxied request opens a new upstream connection. Each project needs a second network. Domain changes still carry the reload weaknesses, though the names they route to stay valid.

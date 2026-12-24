# Control Plane

A modular monolith: one Go binary, one PostgreSQL database and strict package boundaries.

## Modules

| Module | Responsibility | May call |
|---|---|---|
| `identity` | Users, invitations, sessions, password hashing | `audit` |
| `authz` | The role matrix and a single `Authorize` entry point | None |
| `servers` | Registration, enrolment, certificates, status | `jobs`, `audit` |
| `projects` | Projects, members, server access, Git credentials | `secrets`, `audit` |
| `apps` | Applications, variables, volumes | `secrets`, `jobs`, `audit` |
| `deployments` | Deployment lifecycle, history, logs | `apps`, `jobs`, `audit` |
| `routing` | Domains, DNS checks, route snapshots | `apps`, `audit` |
| `jobs` | Durable queue, dispatch, deadlines | None |
| `gateway` | gRPC endpoint and connected-agent registry | `servers`, `jobs`, `deployments`, `routing`, `telemetry` |
| `telemetry` | Metric samples and retention | None |
| `secrets` | Encryption and key versions | None |
| `audit` | Append-only audit records | None |
| `httpapi` | HTTP and WebSocket handlers | All services, never SQL |

Rules:

- Each module exposes a service type. Only that module queries its tables, except for documented read models that join for list pages.
- `jobs` does not know about deployments. It reports results through a handler registered at startup, which avoids an import cycle.
- A state change, its job and its audit record commit in one transaction. The transaction is passed explicitly as an argument.
- No internal event bus. Direct calls are easier to trace.

## Processes inside the binary

| Loop | Interval | Work |
|---|---|---|
| Dispatcher | On notification, with a 5 s poll as backup | Offer pending jobs to connected agents |
| Deadline sweeper | 15 s | Expire jobs, mark silent servers offline |
| Retention | Hourly | Delete old metrics, sessions, tokens and logs |
| Certificate check | Daily | Renew the gateway certificate, warn about expiring agents |

The binary has the subcommands `serve`, `migrate`, `admin create-ca`, `admin create-bootstrap-token` and `version`. `keys rotate` is planned.

## Dispatch

```mermaid
flowchart TD
  start[Job inserted as pending] --> online{Agent connected?}
  online -->|No| wait[Stay pending until deadline]
  wait --> online
  online -->|Yes| slot{Slot free on server?}
  slot -->|No| wait
  slot -->|Yes| offer[Mark dispatched and send JobOffer]
  offer --> ack{Accepted in 30 s?}
  ack -->|Yes| run[running]
  ack -->|Policy refusal| fail[failed]
  ack -->|No answer| retry{Under 3 offers?}
  retry -->|Yes| start
  retry -->|No| fail
```

- One heavy job, a deployment, runs per server at a time. Light jobs such as restart use a second slot.
- Jobs are ordered by creation time within a server.
- One unfinished application job is allowed per application, enforced by a unique index. A conflicting request receives `409 operation_in_progress`.
- A deployment waiting for an offline server expires after 1 hour so that stale code is not released unexpectedly.

## Real-time delivery

The server keeps an in-memory subscription hub. Database commits happen before publication, so a client that reconnects can always recover from the API. Slow subscribers are disconnected once their 256-message buffer fills. They then resume from the last log sequence number.

## Shutdown

On `SIGTERM` the server reports not ready, stops dispatching, tells agents and browsers to reconnect, allows 20 s for requests, then closes the database pool. Running agent jobs are not cancelled.

## Observability

- JSON logs through `log/slog` with `request_id`, `actor_id`, `server_id`, `job_id` and `deployment_id` where known.
- `/healthz` covers the process. `/readyz` also covers database and migration version. `/metrics` is bound to an internal listener and not routed by Caddy.
- OpenTelemetry tracing is off unless an OTLP endpoint is configured. Trace context is carried in jobs so a deployment can be followed into the agent.
- Metrics cover HTTP latency, connected agents, queue depth and age, job outcomes, log bytes and database pool use. IDs are not used as metric labels.

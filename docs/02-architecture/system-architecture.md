# System architecture

## Context

```mermaid
flowchart LR
  user[Browser] -->|HTTPS 443| edge
  subgraph cph[Control Plane host]
    edge[Caddy] --> web[Next.js dashboard]
    edge -->|/api and /install| srv[forgecloud-server]
    srv --> pg[(PostgreSQL)]
  end
  subgraph ms[Managed server, one of many]
    agent[forgecloud-agent] -->|Unix socket| docker[Docker Engine]
    agent -->|Unix socket| caddy[Caddy]
    docker --> apps[Application containers]
    docker --> builder[Short-lived build containers]
    caddy --> apps
  end
  agent -->|outbound gRPC, mTLS, 7443| srv
  visitor[Application visitor] -->|HTTPS 443| caddy
  builder -->|filtered egress| git[Git hosts and registries]
```

Application traffic never passes through the Control Plane. Each managed server has its own Caddy, so an unavailable Control Plane stops management but not applications.

## Components

| Component | Owns | Must not |
|---|---|---|
| Dashboard | Presentation | Hold secrets or make authorisation decisions |
| `forgecloud-server` | Desired state, users, jobs, history | Contact user-supplied URLs, or connect to managed servers |
| PostgreSQL | All durable Control Plane state, including the job queue | |
| `forgecloud-agent` | Execution and observed state on one server | Accept arbitrary commands or listen on a network port |
| Managed Caddy | TLS and routing for that server | Expose its admin API over TCP |
| Build containers | Running untrusted build steps | See the Docker socket, other applications or private networks |

## State ownership

- PostgreSQL holds what users asked for and the history of attempts.
- Docker holds what is running. Containers carry `forgecloud.*` labels so the agent can rediscover them.
- The agent holds a small local record: identity, job journal, active deployment per application and last route snapshot.

When records disagree about what is running, the agent's observation wins. When they disagree about what should run, PostgreSQL wins.

## Deployment sequence

```mermaid
sequenceDiagram
  actor U as Developer
  participant S as forgecloud-server
  participant D as PostgreSQL
  participant A as Agent
  participant B as Build containers
  participant C as Caddy
  U->>S: POST /applications/{id}/deployments
  S->>D: Insert deployment, job and audit record in one transaction
  S-->>U: 202 with deployment
  S->>A: JobOffer over existing stream
  A->>A: Validate against schema and local policy
  A-->>S: JobAccepted
  A->>B: Fetch source at branch head
  A-->>S: Commit SHA and logs
  A->>B: Build image
  B-->>A: Image archive
  A->>A: Load image and start new container
  loop until healthy or timed out
    A->>A: Probe container
  end
  A->>C: Load complete route configuration
  C-->>A: Accepted
  A->>A: Record active deployment, then drain and remove old container
  A-->>S: JobResult succeeded
  S->>D: Finish job and set active deployment in one transaction
  S-->>U: Status event over WebSocket
```

## Data flows

| Flow | Path | Durability |
|---|---|---|
| Commands | API, `jobs` table, agent stream | Durable, at least once |
| Deployment logs | Agent, log RPC, PostgreSQL, WebSocket | Durable, capped at 10 MiB per deployment |
| Runtime logs | Docker, agent, server memory, WebSocket | Not stored centrally |
| Metrics | Agent heartbeat, one-minute row in PostgreSQL | 7 days |
| Routes | Per-server snapshot with a generation number | Converges after reconnect |
| Secrets | Encrypted in PostgreSQL, sent in the job over mTLS | See [secrets](../05-security/secrets-management.md) |

## Failure behaviour

| Failure | Effect | Recovery |
|---|---|---|
| Control Plane stops | No management. Applications keep serving, and running jobs continue | Agents reconnect and deliver results from their journals |
| PostgreSQL stops | API returns 503 and no jobs are dispatched | Restart or [restore](../07-deployment/production-deployment.md#backup-and-restore) |
| Agent stops | Server shows offline, applications show `unknown` but keep serving | systemd restarts it and it reconciles from Docker labels |
| Network cut | Same as above. A running deployment finishes locally | Results are sent on reconnect |
| Build fails | Deployment fails | Active version is untouched |
| New container is unhealthy | Deployment fails | See [strategies](deployment-engine.md#rollout-strategies) |
| Server reboots | Applications are down during the reboot | Docker's restart policy starts containers without the Control Plane |
| Server is lost | Its applications and volumes are lost | Redeploy to a new server and restore volumes from the user's own backups |

## Scaling limits

One `forgecloud-server` process is supported. It holds agent streams and browser subscriptions in memory, and a PostgreSQL advisory lock prevents a second instance from starting its scheduler. The first bottleneck is expected to be deployment log writes, which are batched. Running several replicas needs shared fan-out, which is when Redis earns its place ([ADR-004](architecture-decisions.md#adr-004-postgresql-is-the-job-queue-and-redis-is-deferred)).

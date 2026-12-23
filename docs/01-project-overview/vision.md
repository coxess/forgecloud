# Vision

## Problem

Small teams with their own servers want push-button deployments, HTTPS, logs and rollback without adopting an orchestrator or paying per-service platform fees. Hand-written scripts work until several people, servers and secrets are involved.

## Product

ForgeCloud turns a Git repository with a Dockerfile into a running HTTPS application on a server the user owns. One Control Plane manages many servers through agents that connect outward, so managed servers need no inbound management port.

## Audience

| User | Need |
|---|---|
| Operator | Add servers, control access, see failures, recover from backup |
| Developer | Deploy, read logs, change configuration, roll back |
| Viewer | See status without being able to change anything |

The design target is one organisation, up to 20 servers and 200 applications. See [requirements](requirements.md).

## Principles

1. **Applications outlive the platform.** If the Control Plane or an agent stops, running applications keep serving.
2. **Source code is hostile.** Repositories and build scripts run arbitrary code and are treated that way.
3. **No generic remote shell.** Agents accept a closed set of typed operations.
4. **One obvious mechanism.** One database, one queue, one agent transport.
5. **Honest state.** When an agent is unreachable the dashboard says `unknown`, never the last good value.

## What ForgeCloud is not

- An orchestrator: it does not move applications between servers or schedule by capacity.
- A hosting business platform: it has no billing or isolation suited to mutually hostile customers.
- A managed database product.

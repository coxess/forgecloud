# ForgeCloud engineering blueprint

This directory is the source of truth for ForgeCloud. When code and documentation disagree, one of them is a bug: fix it in the same pull request.

## Reading order

1. [Vision](01-project-overview/vision.md), [scope](01-project-overview/scope.md), [requirements](01-project-overview/requirements.md)
2. [System architecture](02-architecture/system-architecture.md) and [decisions](02-architecture/architecture-decisions.md)
3. [Threat model](05-security/threat-model.md)
4. [Development phases](08-roadmap/development-phases.md), then the document that owns the area you are building

## Which document owns what

Each fact has one owner. Other documents link to it and do not restate it.

| Topic | Owner |
|---|---|
| MVP boundary | [scope](01-project-overview/scope.md) |
| Verified versions, sources, assumptions, open spikes | [research and assumptions](01-project-overview/research-and-assumptions.md) |
| Control Plane modules, scheduler | [control-plane](02-architecture/control-plane.md) |
| Agent behaviour on the server | [remote-agent](02-architecture/remote-agent.md) |
| Wire protocol, job states, retries | [agent-protocol](02-architecture/agent-protocol.md) |
| Fetching source and building images | [build-engine](02-architecture/build-engine.md) |
| Deployment states, containers, rollback | [deployment-engine](02-architecture/deployment-engine.md) |
| Domains, Caddy, TLS | [routing-engine](02-architecture/routing-engine.md) |
| Tables and indexes | [schema-design](03-database/schema-design.md) |
| HTTP conventions and errors | [api-overview](04-api/api-overview.md) |
| Roles and permissions | [authentication](04-api/authentication.md) |
| Threats and controls | [threat-model](05-security/threat-model.md), [security-architecture](05-security/security-architecture.md) |
| Encryption and keys | [secrets-management](05-security/secrets-management.md) |
| Code layout | [repository-structure](06-development/repository-structure.md) |
| Design weaknesses and accepted risks | [architecture-review](09-review/architecture-review.md) |
| Results of experiments | [spike S-1](10-spikes/S-1-rootless-build.md), [spike S-2](10-spikes/S-2-egress.md), [spike S-3](10-spikes/S-3-caddy-reload.md), [spike S-4](10-spikes/S-4-grpc-reconnect.md) |

## Vocabulary

| Term | Meaning |
|---|---|
| Control Plane | The central Go server, its database and the dashboard |
| Agent | The Go binary on each managed server |
| Server | A managed Linux host running one agent |
| Project | A group of applications, and the access and network boundary |
| Application | One deployable service, pinned to one server |
| Deployment | One attempt to make a specific image and configuration live |
| Job | A durable instruction from the Control Plane to one agent |
| Active deployment | The deployment currently receiving an application's traffic |

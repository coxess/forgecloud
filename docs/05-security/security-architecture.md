# Security architecture

How the controls named in the [threat model](threat-model.md) work.

## Agent identity

- The Control Plane has a private CA, created at installation and used only for agent and gateway certificates.
- Agents verify that CA by pin at enrolment, then trust only it, never the system store, for port 7443.
- On each connection the server checks the chain, client-auth usage, URI identity, serial status and server status.
- Rotation of the CA requires trusting both CAs for one certificate lifetime. The format of the stored trust bundle allows several certificates from the start.

## Agent restrictions

The agent treats the Control Plane as able to make mistakes or be compromised.

1. **Closed operations.** The [protocol](../02-architecture/agent-protocol.md#services) has six job types. None contains a command, host path, Docker option or image reference from outside the application's own images.
2. **Independent validation.** The agent repeats format and range checks and does not rely on the API having done them.
3. **Local policy.** `policy.json` sets ceilings for memory, CPU, build time and allowed Git hosts. Only someone with root on the server can change it.
4. **Ownership labels.** Operations apply only to objects with ForgeCloud's label and the expected application ID.
5. **Freshness.** Expired jobs, jobs for another server and repeated job IDs do not run.

Git and `buildctl` run inside containers with argument arrays built by the agent. On the host, `os/exec` is used only for firewall tools with fixed argument lists.

## Docker daemon

- Used only through the local Unix socket. The installer refuses to continue if Docker listens on TCP.
- The socket is never mounted into any container, including Caddy and builders.
- The [container specification](../02-architecture/deployment-engine.md#container-specification) is built by the agent from constants and validated inputs.

## Network controls

Rules for the build network, installed by the agent and checked at start and before every build:

| Chain | Rule |
|---|---|
| `DOCKER-USER` | From the build bridge, drop loopback, private, link-local, carrier-grade NAT, multicast and reserved ranges, then allow TCP 80 and 443 and DNS to the configured resolvers |
| `DOCKER-USER` | From the build bridge, drop everything else |
| `INPUT` | From the build bridge, drop everything to the host itself |

- The server's own public addresses are covered by the `INPUT` rule.
- Build and application containers use explicit resolvers, `1.1.1.1` and `9.9.9.9` by default, because a host's own resolver may be on a blocked private or link-local address. Operators with internal DNS can change the application resolvers in `policy.json`.
- ForgeCloud networks are IPv4 only. This avoids a second rule set, and Caddy still accepts IPv6 visitors through its published ports.
- If the rules are missing and cannot be installed, builds are refused.

Application containers are also blocked from `169.254.0.0/16`, which covers common cloud metadata services, and from the host's own services. Other private addresses are allowed, since applications often need a database on a private network.

## SSRF

The Control Plane makes no request to a user-supplied URL. Its outbound traffic is DNS for domain checks and optional OTLP to an address set by the operator. A "test repository" button is deliberately absent, because it would break this property. The first deployment tests access.

## SSH keys

ForgeCloud stores none in the MVP ([ADR-008](../02-architecture/architecture-decisions.md#adr-008-installation-by-command-without-stored-ssh-credentials)). Any later assisted install must use a credential once in memory without storing it, show the host key fingerprint for confirmation, run only a fixed installer, and connect from a process that applies the same address restrictions.

## HTTP

- Caddy terminates TLS for the dashboard and sets HSTS.
- Content security policy with nonces, `frame-ancestors 'none'`, `nosniff` and a strict referrer policy.
- Timeouts and size limits on all requests, plus [rate limits](../04-api/api-overview.md#rate-limits).
- Validation happens at the edge against OpenAPI and again in the domain layer.

## Configuration

- Environment variables hold non-secret settings. Secrets are read from files named by variables ending in `_FILE`.
- The server refuses to start when secret files are readable by other users, the public URL is not HTTPS or the master key is malformed. An explicit development mode relaxes the HTTPS rule for localhost only.
- Configuration is logged at start with secret values omitted.

## Audit

Recorded: login success and failure, account and role changes, invitations, server registration, enrolment, revocation and grants, credential and variable changes (names only), application, domain and volume changes, deployments and lifecycle actions, and denied access.

An audit write failure fails the operation. An attacker with database owner rights can still alter records, so operators needing stronger evidence should ship the structured log copy elsewhere.

## Supply chain

- Images pinned by digest, Go and JavaScript lock files committed, GitHub Actions pinned to commit SHAs.
- CI runs `govulncheck`, a package audit, an image scan and secret scanning.
- Releases include checksums, an SBOM and build provenance. Signature verification by the installer is required before automatic agent upgrades.

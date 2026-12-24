# Architecture review

A self-review of the draft, completed on 2026-12-23. An independent reviewer should repeat it, especially for the agent, build isolation and PKI.

## Changes made

| Finding | Type | Change |
|---|---|---|
| Redis had no job PostgreSQL could not do | Overengineering | Removed from the MVP, ADR-004 |
| Stored SSH keys were needed once but would be the richest target | Security | Install command, ADR-008 |
| Open registration would let strangers run code | Security | Invitations and a bootstrap token |
| Any project owner could have deployed to any server | Security | Administrator grants servers to projects |
| Developers could redirect a stored Git token to their own host | Security | Credential tied to a host |
| Overlapping containers could corrupt a volume | Correctness | Stop-first when volumes exist |
| Rollback could have referred to deleted volumes | Correctness | Volumes always follow current configuration |
| Blocking metadata addresses could break DNS on some clouds | Operations | Explicit resolvers for containers |
| Restored databases could send old route generations | Operations | Generation bump in the restore procedure |
| Resuming interrupted jobs needed secrets on disk | Complexity | Interrupted jobs fail cleanly |
| Withdrawing a server grant was blocked by deleted applications | Operations | Grants are marked withdrawn |
| Automatic agent upgrade without signatures was a fleet-wide root path | Security | Deferred |

## Remaining weaknesses

| Topic | Assessment |
|---|---|
| Build isolation | The weakest boundary. Untrusted builds share a kernel with applications, using relaxed profiles. Dedicated builders are the real solution |
| Agent privilege | Equivalent to root. Its small interface reduces the risk but cannot remove it |
| Port 7443 | Restrictive networks may block it |
| Single server process | An outage stops management, though not applications |
| CDN-proxied domains | Fail the DNS check |
| Small servers | A build can compete with applications for memory |
| Firewall rules | Host tools may flush them. The agent checks before each build, but a change during one is possible |
| Docker client v0.x | Breaking changes are likely. They are limited to `dockerx` |
| Traffic switch | [ADR-011](../02-architecture/architecture-decisions.md#adr-011-deployments-do-not-reload-caddy) has been measured with Caddy but not with Docker networking and mounts |

## Expected bottlenecks

1. Build time and memory on each managed server
2. One deployment at a time per server
3. Deployment log inserts
4. Agent streams in one process, unlikely to matter within the design target

## MVP realism

The MVP is large. If it must shrink, remove items in this order, keeping security controls intact:

1. Metric history, keeping current values
2. Audit view in the dashboard, keeping the records
3. Runtime log streaming, using `docker logs` on the server
4. Volumes, which also removes stop-first rollout

Do not remove build isolation, egress rules, the health gate or restore testing.

## Risk register

| ID | Risk | Likelihood | Impact | Response |
|---|---|---|---|---|
| R-1 | Rootless BuildKit fails on a supported host | Medium | High | Spike S-1 before other work |
| R-2 | Firewall behaviour differs between hosts | Medium | High | Narrow support list, probe before builds |
| R-3 | Operators lose the master key | Medium | High | Installer warning, checklist, restore drill |
| R-4 | Scope growth delays M1 | High | Medium | Phase 2 exclusions, reduction order above |
| R-5 | Container escape | Low | High | Patching, separate servers |
| R-6 | Certificate authority rate limits | Medium | Medium | DNS check first, staging CA for tests |
| R-7 | Protocol drift between versions | Medium | Medium | Compatibility test with the previous minor version |
| R-8 | Name resolution or the upstream mount does not behave as ADR-011 assumes | Medium | High | Test with Docker before the Phase 2 rollout code |

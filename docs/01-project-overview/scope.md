# Scope

## MVP boundary

| Area | In the MVP | After the MVP |
|---|---|---|
| Accounts | Bootstrap administrator, invitation-based registration, login, sessions, fixed roles | Open registration, SSO, 2FA, API tokens, organisations |
| Servers | Enrolment by install command, status, CPU, RAM and disk | SSH-driven install from the dashboard, automatic agent upgrades |
| Source | HTTPS Git, public or with a token, one branch per application | SSH deploy keys, GitHub App, webhooks, submodules, LFS |
| Build | Dockerfile, built on the target server | Buildpacks, dedicated builders, registry |
| Deploy | Manual trigger, health gate, start-first switch, rollback, history | Push-to-deploy, previews, multiple replicas |
| Runtime | Variables, limits, volumes, start, stop, restart | Cron, one-off tasks, managed databases, volume backup |
| Routing | Custom domains, automatic HTTPS | Wildcards, DNS challenge, load balancing across servers |
| Observability | Deployment logs, live runtime logs, 7 days of basic metrics | Log search, alerts, long retention |
| Operations | Compose install, backup and restore procedure | High availability |

## Scope decisions that may surprise

- **Registration is by invitation.** Anyone who can deploy can run code on your servers, so public sign-up would be an insecure default.
- **Applications need a Dockerfile.** If it is missing, the build fails and names recognised files such as `package.json` or `go.mod`. ForgeCloud does not generate a Dockerfile, because guessing ports and start commands creates a support burden before the core works.
- **The Control Plane host is not a managed server.** Both need ports 80 and 443, and untrusted workloads should not share a host with the master key.
- **An application runs one container.** The exception is the brief overlap during a deployment.
- **Applications cannot change server.** Their volumes are local.

## Non-goals

Kubernetes, Docker Swarm, Windows servers, Compose-file applications and in-browser terminals. A terminal would be the unrestricted shell this design avoids.

Later work is listed in [future features](../08-roadmap/future-features.md).

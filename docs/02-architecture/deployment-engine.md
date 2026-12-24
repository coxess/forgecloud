# Deployment engine

## Deployment types

| Type | Image | Configuration |
|---|---|---|
| `build` | New, from the branch head | Current |
| `redeploy` | From the active deployment | Current, used to apply changed variables or limits |
| `rollback` | From a chosen successful deployment | As stored with that deployment |

Volumes are the exception for `rollback`: mounts always follow the application's current volumes, since an old one may have been deleted.

Every type creates a new deployment record. A deployment stores an encrypted snapshot of its variables and a plain snapshot of its other settings, so history describes what really ran.

## States

```mermaid
stateDiagram-v2
  [*] --> queued
  queued --> preparing: agent accepts
  preparing --> building: type is build
  preparing --> starting: image exists
  building --> starting: image ready
  starting --> verifying: container started
  verifying --> routing: healthy
  routing --> succeeded: traffic switched
  queued --> failed
  preparing --> failed
  building --> failed
  starting --> failed
  verifying --> failed
  routing --> failed
  queued --> cancelled
  preparing --> cancelled
  building --> cancelled
  starting --> cancelled
  verifying --> cancelled
  succeeded --> [*]
  failed --> [*]
  cancelled --> [*]
```

Replacing the upstream file is the commit point. Cancellation is refused from `routing` onwards. A cleanup problem after the switch is a warning, not a failure.

Every application takes this step, with or without a domain. No Caddy load is involved ([ADR-011](architecture-decisions.md#adr-011-deployments-do-not-reload-caddy)).

## Rollout strategies

The strategy follows from whether the application has volumes. It is not a setting.

| | Start-first, no volumes | Stop-first, with volumes |
|---|---|---|
| Order | Start new, verify, switch, drain, stop old | Stop old, start new, verify, switch, remove old |
| Downtime | None expected | From stop until healthy |
| On failure | Remove new. Old was never touched | Remove new, start old again |
| Reason | Safe overlap | Two processes writing one volume can corrupt data |

**Switching** connects the verified container to the project's ingress network, checks that its name resolves there, and replaces the application's upstream file ([ADR-011](architecture-decisions.md#adr-011-deployments-do-not-reload-caddy)). New requests go to the new container from that moment. After 2 s the agent sends the old one `SIGTERM`, allows 30 s, then `SIGKILL`. Applications should finish requests in progress on `SIGTERM`, because one that exits at once drops them. Start-first temporarily needs memory for two containers.

## Container specification

The agent builds the specification itself. The Control Plane supplies only the values shown as inputs.

| Setting | Value |
|---|---|
| Name | `fc-<deployment_id>`. The application is identified by label |
| Image | By ID |
| Labels | `forgecloud.managed`, `project_id`, `application_id`, `deployment_id` under the `forgecloud.` prefix |
| Network | Project network, then also the ingress network once verified. No published ports |
| Environment | Input. ForgeCloud also sets `PORT` to the application's port |
| Memory, CPU | Input, default 512 MiB and 1 CPU, no swap beyond the memory limit |
| Processes | 512 |
| Capabilities | Drop all, then add `CHOWN`, `DAC_OVERRIDE`, `FOWNER`, `KILL`, `NET_BIND_SERVICE`, `SETGID`, `SETUID` |
| Security | `no-new-privileges`, Docker's default seccomp and AppArmor profiles |
| Restart policy | `unless-stopped` |
| Logs | `local` driver, 10 MiB by 3 files |
| Mounts | ForgeCloud named volumes only |

Privileged mode, host networking, host paths, devices and the Docker socket are not expressible in the protocol.

## Health checks

The agent probes the container's address on the project network, so images need no extra tools.

- **HTTP** when a path is configured: any status from 200 to 399 passes, and redirects are not followed.
- **TCP** otherwise: a successful connection passes.

During a deployment the agent probes every 2 s, needs 3 consecutive successes, and allows a configurable window of 60 s by default and 600 s at most. An exited container fails immediately, with its last 100 log lines added to the deployment log.

Afterwards it probes every 30 s. Three failures mark the application `unhealthy`. The agent reports this and does not restart the container, because restart loops can hide a fault or make it worse. Docker restarts containers that exit.

## Application status

| Status | Meaning |
|---|---|
| `not_deployed` | No container exists |
| `running` | Container running and passing checks |
| `unhealthy` | Running and failing checks |
| `crashed` | Exited or restarting repeatedly |
| `stopped` | Stopped by a user |
| `unknown` | Server offline |

`unknown` is computed when read, from server status. The last reported value is kept beside it.

## Start, stop and restart

These act on the active container and do not create a deployment. Stop keeps the container, and its routes return 503. A stopped application stays stopped after a reboot. Restart uses the container's existing configuration, so changed variables require `redeploy`. The dashboard shows when saved settings differ from the running ones.

## Rollback

1. Choose a successful deployment whose image is still retained.
2. Create a `rollback` deployment with that image and its stored configuration.
3. Run the normal rollout, including health checks.

Rollback does not reverse database migrations or volume contents. The dashboard says so before confirmation. If the image is gone, the request fails with `image_not_available`.

## Volumes

- A volume is a Docker named volume, `fc-vol-<volume_id>`, mounted at an absolute path in the container.
- Paths equal to or beneath `/proc`, `/sys`, `/dev` or `/etc`, and `/` itself, are rejected.
- Deleting a volume requires a stopped application. The agent removes the stopped container and then the volume, and the application becomes `not_deployed`. A `redeploy` starts it again without the volume.
- Removing an application keeps its volumes unless deletion is requested explicitly.
- Docker's local volumes have no enforced size limit. Disk use is monitored, and backup is the operator's responsibility in the MVP.

## Failure codes

`image_not_available`, `container_start_failed`, `container_exited`, `health_check_timeout`, `route_apply_failed`, `agent_interrupted`, `deadline_exceeded`, `job_lost`, and the [build codes](build-engine.md#failure-codes).

# Milestones

## M1: First complete deployment

Reached at the end of Phase 2. Demonstrated on two fresh machines, using the browser:

| Step | Evidence |
|---|---|
| 1. User logs in | Session cookie set, dashboard shown |
| 2. User registers a Linux server | Install command shown, status `pending` |
| 3. Agent connects | Status `online` with live metrics |
| 4. User connects a Git repository | Application saved with URL, branch and port |
| 5. User triggers a deployment | `202`, status `queued` |
| 6. ForgeCloud builds an image | Commit SHA and build output appear live |
| 7. Application starts | Health check passes on the remote server |
| 8. Application is reachable on its domain | Browser loads it over valid HTTPS |
| 9. Logs and status appear | Both still correct after a page reload |

M1 also requires that a deliberately broken second deployment leaves the first version serving.

**Not in M1:** volumes, rollback, invitations, runtime logs, charts and a polished installer for the Control Plane.

### Status on 2026-12-25

**M1 is not reached yet.** The nine steps and the broken second deployment pass over HTTP in [`test/e2e`](../../test/e2e/m1_test.go), run by the `e2e` workflow on one Ubuntu 24.04 GitHub runner (amd64) with PostgreSQL, the real server, the real installer and agent, and real Docker.

They also pass in a browser: [`test/browser`](../../test/browser/m1.spec.ts), run by the `browser` workflow on the same kind of runner, drives the dashboard with Playwright in Chromium. The test trusts its own two certificate authorities, adds the enrolment token file to the install command, and restarts the agent once so it reads Caddy's CA.

What these runs do not show:

- Two fresh machines. The Control Plane and the managed server share one runner, which is not a clean install and already has Docker.
- Public DNS and a public certificate authority. A test DNS server answers for the domain, and Caddy issues the certificate from its local CA, which the host is told to trust.
- The production front end of the Control Plane. A small TLS proxy inside each test stands in for it.
- arm64, Debian 13 and a private repository.

## Later milestones

| Milestone | Phase | Shows |
|---|---|---|
| M2: Survives failure | 3 | Agent, server and network interrupted during deployments with correct final state |
| M3: Team ready | 4 | Two projects with different members, servers and secrets, properly separated |
| M4: Version 0.1.0 | 5 | Installed, upgraded and restored by someone who did not build it |

### Phase 3 status on 2026-12-25

The acceptance criteria of [Phase 3](development-phases.md#phase-3-reliable-lifecycle) pass on CI, within the limits below.

| Criterion | Evidence |
|---|---|
| Q-05, restarts do not affect running applications | [`test/e2e`](../../test/e2e/outage_test.go) requests the application every 200 ms while the Control Plane and the agent are killed with `SIGKILL`. No request may fail |
| Q-06, a failed start-first deployment never interrupts the previous version | `test/e2e` with an unhealthy and a broken version, and the [rollout test](../../internal/agent/runtime/docker_integration_test.go) with one that crashes and one that never listens, both under constant requests |
| Q-07, a Control Plane crash loses no accepted deployment | `test/e2e` kills it at queued, building, verifying and routing, and once with a deployment the agent had not seen |
| Volume data after a failed stop-first deployment | The [failure test](../../cmd/forgecloud-agent/docker_integration_test.go) checks a marker file after a crash, a health timeout, a cancel, a deadline and agent kills |
| No orphaned containers | Both kill tests list the containers after each case |

The `runtime` workflow runs the rollout and failure tests on real Docker, amd64 and arm64. In the failure test the agent is the real program, the Control Plane is a test double, and the network is cut by a TCP proxy during preparing, starting, verifying, routing and building.

What is not shown, so **M2 is not claimed**:

- The server, the agent and the network fail on one runner. There are no two machines, no host reboot and no Docker Engine restart.
- The Control Plane is not killed during the preparing and starting states, which pass too quickly to aim at, or during a stop, start, restart or removal job.
- The agent is not killed during preparing. A cut connection is not packet loss.
- The volume cases do not run against the real Control Plane.
- `test/e2e` runs on amd64 only.

## Start here

The first implementation task is spike S-1, because the build design depends on it. If rootless BuildKit cannot run acceptably on supported hosts, ADR-003 must change before the deployment code is written.

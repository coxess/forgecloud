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

## Later milestones

| Milestone | Phase | Shows |
|---|---|---|
| M2: Survives failure | 3 | Agent, server and network interrupted during deployments with correct final state |
| M3: Team ready | 4 | Two projects with different members, servers and secrets, properly separated |
| M4: Version 0.1.0 | 5 | Installed, upgraded and restored by someone who did not build it |

## Start here

The first implementation task is spike S-1, because the build design depends on it. If rootless BuildKit cannot run acceptably on supported hosts, ADR-003 must change before the deployment code is written.

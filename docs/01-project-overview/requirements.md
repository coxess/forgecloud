# Requirements

IDs are referenced from the [roadmap](../08-roadmap/development-phases.md) and tests.

## Functional

| ID | Requirement |
|---|---|
| F-01 | The first administrator is created with a one-time bootstrap token |
| F-02 | Invited users register, log in, log out and revoke sessions |
| F-03 | Every request is authorised by instance role or project role |
| F-04 | An administrator registers a server and receives a one-time install command |
| F-05 | Server status and CPU, RAM and disk use are visible |
| F-06 | Members create projects and applications according to role |
| F-07 | An application has an HTTPS Git URL, branch, Dockerfile path and optional credential |
| F-08 | A deployment fetches, builds, starts, verifies and routes an application |
| F-09 | Deployment status and logs update live and survive a page reload |
| F-10 | Applications can be started, stopped and restarted |
| F-11 | Deployment history is available and an earlier image can be restored |
| F-12 | Environment variables are encrypted, and those marked secret are write-only |
| F-13 | Volumes persist across deployments |
| F-14 | Custom domains get HTTPS automatically |
| F-15 | Runtime logs and container resource use are visible |
| F-16 | Security-relevant and state-changing actions are audited |

## Quality

| ID | Requirement | Check |
|---|---|---|
| Q-01 | Supports 20 connected agents, 200 applications and 5 parallel deployments across servers | Load test with simulated agents |
| Q-02 | API p95 below 300 ms at Q-01 load, excluding streams | Load test |
| Q-03 | Log line reaches the browser within 2 s at p95 | Timestamped end-to-end test |
| Q-04 | A server shows offline within 60 s of losing contact | Network cut test |
| Q-05 | Running applications are unaffected by Control Plane or agent restarts | End-to-end test |
| Q-06 | A failed start-first deployment never interrupts the previous version | End-to-end test with continuous requests |
| Q-07 | A Control Plane crash loses no accepted deployment | Kill test at each job state |
| Q-08 | Secrets never appear in API responses, structured logs or audit records | Canary-value test |
| Q-09 | Agent uses under 100 MiB RSS when idle | Measured in CI on Linux |
| Q-10 | Restore from backup is documented and tested before release | Restore drill |

These figures are design targets, not measurements.

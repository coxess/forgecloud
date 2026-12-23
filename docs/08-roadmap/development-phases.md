# Development phases

Phases are ordered so that a complete deployment works as early as possible. Each phase ends with a usable, tested system. No calendar estimates are given because team size is unknown.

```mermaid
flowchart LR
  p0[0 Foundations and spikes] --> p1[1 Login and connected agent]
  p1 --> p2[2 Deployment slice, M1]
  p2 --> p3[3 Reliable lifecycle]
  p3 --> p4[4 Complete MVP features]
  p4 --> p5[5 Hardening and release]
```

## Phase 0: Foundations and spikes

- **Objective:** Remove the largest unknowns and create a repository where quality checks run from the start.
- **Features:** None visible to users.
- **Technical tasks:** Run spikes [S-1 to S-4](../01-project-overview/research-and-assumptions.md#phase-0-spikes) as throwaway code. Create the module layout, import linter, CI, Taskfile, migrations, code generation and VM-based test environment. Write the first `openapi.yaml` and `agent.proto`.
- **Dependencies:** Approval of this blueprint.
- **Deliverables:** Spike reports, any superseding ADRs, a green CI pipeline and an empty server that starts and reports ready.
- **Acceptance criteria:** Every spike has a recorded pass or an approved fallback. A new developer reaches a running environment using only the documentation.
- **Testing:** CI fails on a deliberate import violation, on the deprecated Docker module and on stale generated code.

## Phase 1: Login and connected agent

- **Objective:** Establish identity for people and machines.
- **Features:** F-01, login and logout from F-02, F-04, F-05.
- **Technical tasks:** Sessions, `authz` with the full role matrix, audit writes, encryption module, internal CA, enrolment, mTLS gateway, heartbeat, reconnection, certificate renewal, agent installer, server list and detail pages.
- **Dependencies:** Phase 0, S-4.
- **Deliverables:** An administrator can add a server and watch its live status.
- **Acceptance criteria:** Install command to online works on every supported system. Disconnecting the network shows offline within 60 s (Q-04). A revoked agent cannot reconnect.
- **Testing:** All certificate and token cases in [agent communication](../06-development/testing-strategy.md#agent-communication), and session and CSRF tests.

## Phase 2: Deployment slice

- **Objective:** Reach [milestone M1](milestones.md#m1-first-complete-deployment).
- **Features:** F-08 and F-09 for start-first applications, with minimal F-06, F-07, F-12 and F-14.
- **Technical tasks:** Job queue and dispatcher, agent journal, fetch, rootless build, egress rules, container creation, health gate, Caddy snapshots, domain check, log pipeline, WebSocket, and pages for project, application and deployment.
- **Dependencies:** Phase 1, S-1, S-2, S-3.
- **Deliverables:** A public or token-protected repository served over HTTPS on a custom domain.
- **Acceptance criteria:** The nine M1 steps pass in an automated browser test on fresh VMs. A failed build or health check leaves the earlier version serving.
- **Testing:** Fixture applications except volumes, malicious repository tests, duplicate offer and log resume tests.

Security controls for builds belong in this phase, not Phase 5. The slice may be narrow, but it must not run untrusted code without its sandbox.

## Phase 3: Reliable lifecycle

- **Objective:** Make deployments dependable when things fail.
- **Features:** F-10, F-11, F-13, cancellation, redeploy.
- **Technical tasks:** Rollback and configuration snapshots, image retention, volumes and stop-first rollout, restart recovery, reconciliation, deadlines, start, stop, restart, removal, continuous health status.
- **Dependencies:** Phase 2.
- **Deliverables:** Full deployment engine as documented.
- **Acceptance criteria:** Q-05, Q-06 and Q-07 pass. No test leaves orphaned containers.
- **Testing:** Agent and server killed in every phase, network cut in every job state, volume data intact after a failed stop-first deployment.

## Phase 4: Complete MVP features

- **Objective:** Make the platform usable by a team.
- **Features:** Remaining F-02, F-03 management pages, F-06, F-07, F-12, F-15, F-16.
- **Technical tasks:** Invitations, members, server grants, Git credential management, variable editor, runtime logs, metrics and charts, audit view, overview page, and all domain states.
- **Dependencies:** Phase 3. Pages for finished APIs can proceed in parallel.
- **Deliverables:** Every MVP item in [scope](../01-project-overview/scope.md#mvp-boundary).
- **Acceptance criteria:** Generated access tests cover every endpoint. Core tasks work by keyboard and on a phone-sized screen.
- **Testing:** Role matrix, canary secrets (Q-08), browser tests for each main task, automated accessibility checks.

## Phase 5: Hardening and release

- **Objective:** Make it safe for others to install.
- **Features:** No new product features.
- **Technical tasks:** Control Plane installer, backup and restore, key rotation, upgrade path, load tests, retention, release pipeline with checksums and SBOM, external security review, operator guide.
- **Dependencies:** Phase 4, and a chosen licence.
- **Deliverables:** Version 0.1.0.
- **Acceptance criteria:** Q-01 to Q-10 are measured and met or revised openly. A restore drill succeeds. No unresolved high-severity finding.
- **Testing:** Upgrade from the previous build with data, restore to a new host, load test, a multi-day soak test.

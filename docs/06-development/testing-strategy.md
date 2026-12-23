# Testing strategy

| Level | Runs against | When |
|---|---|---|
| Unit | Pure logic, fake clock | Every push |
| Integration | Real PostgreSQL, Docker and Caddy | Every push |
| Protocol | Real gRPC and TLS in one process, network faults injected | Every push |
| End to end | Fresh VMs with Control Plane and agent | Before merge to main and nightly |
| Security | Attack fixtures and scans | Mixed, see below |

SQL and Docker behaviour are not mocked. A mocked database proves little about constraints, locking or transactions.

## Unit

State transitions, role matrix, input validation, backoff, encryption, Caddy rendering, log splitting and scrubbing. Validators for Git URLs, branches and paths are fuzzed.

## Integration

- Every query, constraint and migration.
- Two dispatchers racing for one job.
- API handlers validated against OpenAPI.
- `dockerx` against each supported Docker version.
- Caddy: rejected configuration leaves the earlier one active, and the admin API stays on its socket after a load.

## Agent communication

| Case | Expected |
|---|---|
| Expired, revoked, foreign or missing certificate | Refused |
| Used, expired or wrong enrolment token | Refused, and concurrent use succeeds once |
| Same offer sent twice | Runs once |
| Stream cut in each job state | Correct final state, no duplicate container |
| Result lost before acknowledgement | Sent again |
| Slow log reader | Heartbeats continue |
| Half-open connection | Detected within 45 s |
| Previous minor agent version | Works |

## Deployment

Fixture applications: healthy, slow start, never healthy, crashes at start, ignores `SIGTERM`, uses a volume, needs a build secret, exceeds memory, has a failing build and has no Dockerfile.

Each is checked for final state, error code and leftover containers. Q-06 is tested with constant requests during a switch. The agent is killed in each phase, and the tests then check the outcome described in [restart during a job](../02-architecture/remote-agent.md#restart-during-a-job).

## Security

- Every endpoint is called with every role and as a non-member. The test is generated from OpenAPI, so a new endpoint without a declared permission fails.
- Malicious repositories: symlinked Dockerfile, path traversal, fork bomb, disk fill, huge log line, attempts to reach metadata, private ranges, the host and the Docker socket.
- Forged jobs sent directly to an agent: another server's ID, excessive limits, bad paths, unknown types.
- Canary secrets searched for in logs, API responses, `jobs`, audit records and agent files.
- WebSocket from another origin, and after session revocation.

## End to end

The core test is the [first milestone](../08-roadmap/milestones.md#m1-first-complete-deployment), run through the browser with Playwright. It uses a local Git server, DNS and ACME server on a non-private test range, so it needs no public service and does not weaken egress rules.

## Policy

Flaky tests are fixed or removed within a week. Coverage is reported without a numeric target, but `authz`, `secrets`, `policy` and job transitions must have every branch tested.

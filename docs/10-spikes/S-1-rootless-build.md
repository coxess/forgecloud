# Spike S-1: rootless builds on a Docker host

Run on 2026-12-25. **Result: passes on Ubuntu 24.04, amd64 and arm64, with Docker 28.** Debian 13 and Docker 29, both part of A-5, have not been tried.

## Question

Does the rootless builder of the [build engine](../02-architecture/build-engine.md) work without `--privileged` and without disabling the user namespace restriction host-wide?

## Setup

- GitHub runners `ubuntu-24.04` and `ubuntu-24.04-arm`, Docker Engine 28.0.4, with `kernel.apparmor_restrict_unprivileged_userns` set to 1 by the workflow.
- The real engine of `internal/agent/build`, fetching the [fixtures](../../test/spikes/s1buildkit) from this repository. BuildKit v0.35.2 rootless, pinned by digest.
- Code: [spike_test.go](../../test/spikes/s1buildkit/spike_test.go), run by the [spikes workflow](../../.github/workflows/spikes.yml).

## Results

Runs [51701726027](https://github.com/coxess/forgecloud/actions/runs/51701726027) and [51701812142](https://github.com/coxess/forgecloud/actions/runs/51701812142) passed every S-1 case on both architectures.

| Case | Observed |
|---|---|
| Sample build with `apparmor=unconfined` | Passes. `RUN` steps are root inside a user namespace that maps to user 1000 |
| Sample build with the `forgecloud-buildkit` profile loaded | Passes, the second build uses the cache, the image runs |
| Build secret | Readable in its step, absent from the log, image inspect and history |
| Failing step, memory limit, time limit | `build_failed`, `build_out_of_memory`, `build_timeout` |
| Missing branch, missing repository, wrong token | `git_ref_not_found`, `git_auth_failed` |
| Dockerfile or context linking out of the repository | `dockerfile_not_found` |
| 4,000 processes under a limit of 1,024 | The build fails and the host keeps working |

The scoped profile was not needed for these builds on the runners. Runner images are not stock installations, so the profile stays: the agent uses it when it is loaded.

## Not covered

- A successful fetch of a private repository. Only refusal was observed. Git 2.53 reading a read-only credential file was checked outside Docker.
- The 1 GiB source limit, the 5 GiB cache limit, the refusal of redirects and the disk preflight on a full disk.

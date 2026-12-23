# Build engine

Builds run on the application's own server, driven by the agent, inside disposable containers. This removes the need for a registry and always produces an image for the right CPU architecture. The cost is that builds compete with running applications for resources, so they are limited. See [ADR-003](architecture-decisions.md#adr-003-build-on-the-target-server).

## Lifecycle

```mermaid
flowchart LR
  pre[Preflight: disk, policy] --> fetch[Fetch container: git]
  fetch --> detect[Check Dockerfile]
  detect --> build[Builder container: rootless BuildKit]
  build --> load[Load image into Docker]
  load --> check[Record image ID and labels]
  check --> clean[Remove containers and workspace]
  fetch -.->|error| clean
  detect -.->|error| clean
  build -.->|error| clean
```

## Fetch

- Runs the Git CLI in a pinned ForgeCloud helper image as a non-root user, on the restricted build network.
- Arguments are built as an array from validated fields, with `--` before the URL. No shell is involved.
- Performs a depth 1 fetch of the configured branch, resolves the commit SHA and reports it.
- `GIT_TERMINAL_PROMPT=0`, only the `https` protocol allowed, redirects refused, hooks disabled, submodules and LFS not fetched.
- A credential is mounted as a file on tmpfs and read by a credential helper. It is absent from arguments, environment, `.git/config` and the build stage.
- Limits: 5 minutes, and 1 GiB of workspace checked during the fetch.

Because the network blocks private addresses at connection time, DNS rebinding cannot bypass the URL check.

## Detection

The builder looks for the configured Dockerfile, `Dockerfile` by default, inside the configured context directory. Absolute paths and `..` are rejected by the API and again by the agent. The agent opens paths through `os.Root`, so a symlink cannot escape the workspace.

If the Dockerfile is missing, the deployment fails with `dockerfile_not_found` and lists recognised project files.

## Build

Each build gets a new container from the pinned `moby/buildkit` rootless image. The agent runs `buildctl`, which that image includes, with fixed arguments:

```text
buildctl build
  --frontend dockerfile.v0
  --local context=/workspace/<context>
  --local dockerfile=/workspace/<dockerfile directory>
  --opt filename=<dockerfile name>
  --opt label:forgecloud.deployment_id=<id>
  --secret id=<NAME>,src=/run/forgecloud-secrets/<NAME>
  --output type=docker,name=forgecloud/<application_id>:<deployment_id>,dest=/output/image.tar
  --progress plain
```

Running `buildctl` in the container keeps the large BuildKit Go module out of the agent and keeps client and daemon versions equal.

| Control | Setting |
|---|---|
| User | Non-root, inside a user namespace |
| Docker socket | Never mounted |
| Security options | The relaxed seccomp, AppArmor and system path settings rootless BuildKit documents. Not `--privileged` |
| Resources | 2 CPUs, 2 GiB memory, 1024 processes, adjustable downward by local policy |
| Time | 20 minutes |
| Network | Dedicated bridge with [egress rules](../05-security/security-architecture.md#network-controls) |
| Workspace | Source mounted read-only, separate output directory |
| Cache | One volume per application, limited to 5 GiB |

A cache shared between applications would let one build poison another through named cache mounts, which is why it is per application.

The relaxed security options weaken the builder's own container boundary. User namespaces compensate in part, and the remaining risk is recorded in the [threat model](../05-security/threat-model.md#residual-risks). Spike S-1 must prove this configuration.

## Build-time secrets

Variables marked `available_at_build` are exposed as BuildKit secrets. A Dockerfile must request each one:

```dockerfile
RUN --mount=type=secret,id=NPM_TOKEN,env=NPM_TOKEN npm ci
```

ForgeCloud does not pass them as build arguments, because those can remain in image metadata. A Dockerfile can still copy a secret into a layer, and ForgeCloud cannot prevent that.

## Publishing the artifact

The agent loads the archive with `ImageLoad`, inspects the expected tag, and records the resulting image ID. Containers are always created from the image ID. A malicious archive could overwrite a tag, but it cannot change what another deployment's recorded ID refers to.

Images stay on the server. There is no registry in the MVP, so a lost server needs a rebuild.

## Failure codes

| Code | Meaning |
|---|---|
| `insufficient_disk` | Preflight threshold not met |
| `git_auth_failed`, `git_ref_not_found`, `git_unreachable` | Fetch problems |
| `source_too_large` | Workspace limit exceeded |
| `dockerfile_not_found` | Nothing to build |
| `build_failed` | A build step returned an error |
| `build_timeout`, `build_out_of_memory` | Limits reached |

## Extension point

The agent defines a `Builder` interface that turns a workspace into an image ID. Buildpacks would be a second implementation. No plugin system is planned.

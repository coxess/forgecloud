# Images

The agent uses one third-party image for both halves of a build: the rootless
BuildKit image carries `git` for the fetch and `buildctl` with `buildkitd` for
the build. ForgeCloud therefore publishes no helper image of its own.

The pin is the constant `BuildKitImage` in `internal/agent/build/engine.go`, a
tag plus the digest of the multi-architecture index. To update it, take both
from a BuildKit release, change the constant and run the `spikes` workflow.

`apparmor/forgecloud-buildkit` must be loaded on hosts that restrict
unprivileged user namespaces. The agent uses it when it is loaded.

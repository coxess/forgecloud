# Provisioning a managed server

## Requirements

- Ubuntu 24.04 or Debian 13 on amd64 or arm64, with root access
- Docker Engine 28 or 29, iptables backend, not rootless, not in Swarm mode
- Inbound TCP 80 and 443 from the internet, with both ports free
- Outbound TCP 7443 to the Control Plane, and 80 and 443 for builds and certificates
- 2 GiB memory at least, and 4 GiB recommended when building on the server

## Steps

Projects, the Caddy proxy and firewall rules arrive with deployments. Today the agent enrols, connects and reports status and metrics, so step 5 and the last installer step below do not apply yet.

1. In the dashboard choose **Add server** and enter a name and public address.
2. Connect with your own SSH access and run the displayed command.
3. Paste the enrolment token when asked. For automation, see the options below.
4. Wait for the dashboard to show **online**.
5. Grant the server to a project.

## What the installer does

1. Checks every requirement and stops with a specific message before changing anything.
2. Asks before installing Docker from Docker's official repository if it is missing.
3. Downloads the agent for the architecture and verifies its checksum.
4. Creates directories, a systemd unit and default `policy.json`, and loads the AppArmor profile of the builder.
5. Enrols, starts the service and confirms the connection.
6. The agent then creates its networks, firewall rules and Caddy container.

Running it again upgrades or repairs an installation and keeps identity and policy.

## Installer options

| Option | Meaning |
|---|---|
| `--server host:port`, `--ca-pin sha256:<hex>` | Required on first install, remembered afterwards |
| `--token-file path` | Read the token from a file of mode 0600 instead of asking. The agent deletes it after use |
| `--install-docker` | Install Docker without asking |
| `--reenroll` | Replace the identity of an enrolled server |
| `--download-url url` | HTTPS base for the binaries, by default `https://<server host>/install` |

The installer refuses a token given on the command line. It requires at least 1800 MiB of memory and warns below 4 GiB.

## Agent commands

```text
forgecloud-agent enroll [--server host:port] [--ca-pin sha256:...] [--token-file path] [--force]
forgecloud-agent run
forgecloud-agent uninstall [--remove-workloads [--remove-volumes]]
forgecloud-agent version
```

## systemd

The unit uses `Restart=always`, starts after Docker, and sets `NoNewPrivileges`, `ProtectSystem=strict` with explicit writable paths (the state directory, the runtime directory `/run/forgecloud-agent` for build credentials and the `iptables` lock), `ProtectHome` and `PrivateTmp`. These reduce accidents, but do not contain a process that controls Docker.

## Removal

`forgecloud-agent uninstall` stops the service and removes its binary, identity and local state. It keeps `policy.json`. Once the agent creates firewall rules, containers and volumes, uninstall will also remove the rules. Containers and volumes will stay unless `--remove-workloads` is given, and volumes also need `--remove-volumes`. The current agent creates none of these, so the two flags have no effect.

## Problems

| Symptom | Check |
|---|---|
| Stays pending | Outbound 7443, system clock, token age |
| Certificate rejected | Clock, revocation, agent offline for longer than its certificate |
| Domain stays at provisioning | Port 80 and 443 from outside, stray AAAA record |
| Builds refused | Disk space, firewall rules in the agent log |

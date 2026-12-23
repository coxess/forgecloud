# Provisioning a managed server

## Requirements

- Ubuntu 24.04 or Debian 13 on amd64 or arm64, with root access
- Docker Engine 28 or 29, iptables backend, not rootless, not in Swarm mode
- Inbound TCP 80 and 443 from the internet, with both ports free
- Outbound TCP 7443 to the Control Plane, and 80 and 443 for builds and certificates
- 2 GiB memory at least, and 4 GiB recommended when building on the server

## Steps

1. In the dashboard choose **Add server** and enter a name and public address.
2. Connect with your own SSH access and run the displayed command.
3. Paste the enrolment token when asked. For automation, use `--token-file`.
4. Wait for the dashboard to show **online**.
5. Grant the server to a project.

## What the installer does

1. Checks every requirement and stops with a specific message before changing anything.
2. Asks before installing Docker from Docker's official repository if it is missing.
3. Downloads the agent for the architecture and verifies its checksum.
4. Creates directories, a systemd unit and default `policy.json`.
5. Enrols, starts the service and confirms the connection.
6. The agent then creates its networks, firewall rules and Caddy container.

Running it again upgrades or repairs an installation and keeps identity and policy.

## systemd

The unit uses `Restart=always`, starts after Docker, and sets `NoNewPrivileges`, `ProtectSystem=strict` with explicit writable paths, `ProtectHome` and `PrivateTmp`. These reduce accidents, but do not contain a process that controls Docker.

## Removal

`forgecloud-agent uninstall` stops the service and removes its binary, identity and firewall rules. Containers and volumes stay unless `--remove-workloads` is given, and volumes need a second explicit flag.

## Problems

| Symptom | Check |
|---|---|
| Stays pending | Outbound 7443, system clock, token age |
| Certificate rejected | Clock, revocation, agent offline for longer than its certificate |
| Domain stays at provisioning | Port 80 and 443 from outside, stray AAAA record |
| Builds refused | Disk space, firewall rules in the agent log |

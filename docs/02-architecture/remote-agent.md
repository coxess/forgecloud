# Remote agent

`forgecloud-agent` is a static Go binary run by systemd. It opens one outbound connection and listens on no network port.

## Privilege

The agent controls Docker and firewall rules, so it is equivalent to root and runs as root. Placing it in the `docker` group would look safer without being safer. Protection comes from what it accepts, described in [security architecture](../05-security/security-architecture.md#agent-restrictions).

## Local files

| Path | Content | Mode |
|---|---|---|
| `/etc/forgecloud-agent/agent.env` | Control Plane address, CA pin, log level | 0600 |
| `/etc/forgecloud-agent/policy.json` | Local limits the Control Plane cannot change | 0600 |
| `/var/lib/forgecloud-agent/identity/` | Private key, certificate, CA certificate | 0700 directory |
| `/var/lib/forgecloud-agent/jobs/` | One journal file per job, without secrets | 0700 directory |
| `/var/lib/forgecloud-agent/status.json` | Connection state, which the installer waits for | 0600 |
| `/var/lib/forgecloud-agent/state.json` | Active deployment per application, last route snapshot | 0600 |
| `/var/lib/forgecloud-agent/upstreams/<application_id>` | Address of the active container, read by Caddy | 0644 |
| `/var/lib/forgecloud-agent/work/` | Temporary build workspaces | 0700 directory |

Files are replaced atomically: write a temporary file, sync it, rename it, sync the directory. A local database is unnecessary for this amount of data.

## Lifecycle

```mermaid
stateDiagram-v2
  [*] --> Unenrolled
  Unenrolled --> Connecting: enrolment succeeds
  Connecting --> Reconciling: stream open and Hello accepted
  Reconciling --> Ready: inventory exchanged
  Ready --> Connecting: stream lost
  Ready --> Draining: SIGTERM
  Connecting --> Revoked: certificate rejected
  Draining --> [*]
  Revoked --> [*]
```

## Registration

1. An administrator creates a server record and receives an install command with a single-use token, valid for 30 minutes, and the SHA-256 pin of the internal CA public key.
2. The installer checks the operating system, Docker version, firewall backend and ports 80 and 443, then installs the binary after verifying its checksum.
3. The agent creates an ECDSA P-256 key locally. The private key never leaves the server.
4. It connects to port 7443, accepts only a chain matching the CA pin, and sends the token with a certificate signing request.
5. The Control Plane consumes the token atomically and returns a 30-day client certificate whose URI name is `forgecloud://server/<server_id>`. It ignores any identity requested in the CSR.
6. The agent deletes the token and opens its stream.

Renewal starts when a third of the lifetime remains, using the current certificate. An agent offline until expiry must be enrolled again with a new token for the same server record. Containers keep running throughout.

## Heartbeat

Every 15 s the agent sends CPU, memory and disk use, Docker availability, and the state of each managed container. The server is marked offline after 45 s of silence, checked every 15 s. gRPC keepalive detects dead connections separately.

## Job execution

1. Check the message against its schema, `server_id`, expiry and local policy.
2. Return the stored outcome if the journal already contains this job ID.
3. Write the journal entry, then accept.
4. Run the handler with a context limited by the job deadline.
5. Write each phase to the journal before reporting it.
6. Store the result and send it until the Control Plane acknowledges it. Acknowledged entries are removed after 7 days.

Handlers are Go functions selected by a typed message. There is no handler that accepts a command string.

### Restart during a job

The agent never resumes a half-finished job. On start it examines each unfinished entry:

- If the application's upstream file names the job's container, the switch had already happened. The agent finishes cleaning up and reports success. That file, not `state.json`, is authoritative here.
- Otherwise it removes that job's containers and workspace, restarts the previous container if the job had stopped it, and reports `agent_interrupted`.

If this cleanup fails, for example because Docker does not answer yet, the agent tries again every 5 s for 5 minutes and runs no other job for that application meanwhile.

## Logs

- Deployment logs are split into lines, limited to 16 KiB each, scrubbed of known secret values, and sent in batches of 64 KiB or 250 ms. Unacknowledged batches are held in a 1 MiB memory buffer that applies back-pressure to the build.
- A job result is sent after the Control Plane has acknowledged the job's log, or after 10 s without that.
- If the connection is lost, logs go to a file in the workspace, capped at 10 MiB, and are sent on reconnect.
- Runtime logs are read from Docker only while someone is watching. Containers use Docker's `local` log driver with rotation.

## Housekeeping

- Keep the active image and the 5 most recent successful images per application. Remove older ones.
- Remove stopped build containers and workspaces on start and after each job.
- Refuse a new build when free disk space is below 5 GiB or 10 percent, whichever is larger.
- Touch only objects with the `forgecloud.managed=true` label. Never run a global Docker prune.

## Upgrades

For the MVP an administrator runs the installer again. It verifies the checksum, keeps the previous binary, restarts the service, and restores the old binary if the new one fails to connect within 60 s. Containers are not affected.

The Control Plane supports the current and previous protocol minor version, so it is upgraded first and agents afterwards. The dashboard marks outdated agents. Remote automatic upgrades wait for signed releases, because they would otherwise let a compromised Control Plane replace root binaries everywhere.

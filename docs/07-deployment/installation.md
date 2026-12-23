# Installing the Control Plane

> This describes the installation to be built. No release exists yet.

## Requirements

| Item | Minimum |
|---|---|
| Host | Dedicated, 2 vCPU, 4 GiB memory, 40 GiB disk |
| System | Ubuntu 24.04 or Debian 13 |
| Software | Docker Engine 28 or 29 with the Compose plugin |
| DNS | One name pointing at the host |
| Inbound | TCP 80 and 443 from users, TCP 7443 from managed servers |

These sizes are starting estimates to be checked by load tests. Do not deploy applications to this host.

## Services

| Service | Published ports | Persistent data |
|---|---|---|
| `caddy` | 80, 443 | Certificates |
| `web` | None | None |
| `server` | 7443 | Keys mounted read-only |
| `postgres` | None | Database volume |

`server` runs as a non-root user without the Docker socket. A one-off `migrate` service runs before it starts.

Docker-published ports are not filtered by ufw, so restrict 7443 at the provider firewall or in `DOCKER-USER`.

## Steps

1. Download the release archive and verify its checksum.
2. Run `./install.sh`. It asks for the domain and contact email, then creates `/etc/forgecloud/` with the master key, CA, database password and Compose environment file. It never replaces existing keys.
3. Back up `/etc/forgecloud/master.key` and the CA directory somewhere other than the database backups.
4. Run `docker compose up -d`.
5. Create a bootstrap token, valid for 30 minutes:

   ```bash
   docker compose exec server forgecloud-server admin create-bootstrap-token
   ```

6. Open `https://<domain>/setup`, enter the token and create the administrator. The endpoint stops working once an administrator exists.
7. [Add a server](server-provisioning.md).

## Verification

`docker compose ps` shows healthy services, the dashboard has a valid certificate, and port 7443 rejects a client without a certificate for anything but enrolment.

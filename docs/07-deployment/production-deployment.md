# Operating in production

## Checklist

- [ ] Control Plane on its own host with automatic security updates
- [ ] Port 7443 limited to managed servers where addresses are stable
- [ ] Master key and CA backed up separately, and a restore tested
- [ ] Database backup scheduled and copied off the host
- [ ] Volume backups arranged on managed servers
- [ ] `/readyz` monitored from outside
- [ ] At least two administrators

## Backup and restore

| Item | Method | Frequency |
|---|---|---|
| PostgreSQL | `pg_dump --format=custom`, encrypted and copied elsewhere | Daily |
| `/etc/forgecloud` | Encrypted copy, separate from the database | After installation and key rotation |
| Application volumes | Operator's own tool, using application-aware dumps for databases | Per application |

With daily dumps, up to a day of Control Plane changes can be lost. Running applications are not affected. Operators needing less loss can use PostgreSQL's continuous archiving.

To restore:

1. Install the same ForgeCloud version on a new host.
2. Restore `/etc/forgecloud`, then the database, before starting `server`.
3. Point DNS to the new host. Agents reconnect because the CA is unchanged.
4. Compare each application's active deployment with what agents report. A deployment newer than the backup is shown as unrecognised, and deploying again resolves it.

After a restore, route generations could be lower than those agents hold, which they would ignore. The restore procedure therefore runs `forgecloud-server admin bump-route-generations`, which raises every generation by one million.

## Upgrades

1. Read the release notes and back up.
2. Update the pinned version and run `docker compose pull`.
3. Stop `server`, run `migrate`, and start everything. Expect a brief management outage while applications keep serving.
4. Upgrade agents one server at a time by running the installer.

If an upgrade fails after migration, restore the backup and the earlier version. Down migrations are not supported.

## Monitoring

Scrape the internal metrics address with Prometheus. Useful alerts:

| Condition | Meaning |
|---|---|
| Server offline for 5 minutes | Agent, host or network fault |
| Oldest pending job on an online server over 10 minutes | Dispatch problem or long queue |
| Managed disk above 85 percent | Builds will soon be refused |
| Agent certificate under 5 days from expiry | Renewal is failing |
| Route generation not applied for 5 minutes | Caddy or agent fault |
| `readyz` failing | Database or migration fault |

ForgeCloud does not send alerts in the MVP.

## Control Plane outage

Applications, certificates and restarts after reboot continue without it. Deployments, configuration changes and dashboard access do not. Agent certificates allow at least 10 days of outage when renewal is healthy. After expiry agents need enrolment again.

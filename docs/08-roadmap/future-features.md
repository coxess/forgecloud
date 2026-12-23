# Future features

Nothing here is committed. An item moves into a phase when users need it and its prerequisite is met.

| Feature | Value | Prerequisite or concern |
|---|---|---|
| Dedicated builder and registry | Isolates builds, supports small servers | Registry credentials, image cleanup |
| Webhook deployments | Push to deploy | Signature checks, replay protection, queue replacement rules |
| GitHub App | Better than personal tokens | Token refresh, installation flow |
| SSH deploy keys | Hosts without HTTPS tokens | Host key verification, egress on port 22 |
| Buildpacks | No Dockerfile needed | Fits the `Builder` interface |
| API tokens and CLI | Automation | Scoped, expiring tokens |
| 2FA and OIDC login | Stronger accounts | Recovery process |
| Alerts | Faster response | Outbound webhooks bring back SSRF risk |
| Automatic agent upgrades | Less work | Signed releases verified by the agent |
| Volume backups | Data safety | Consistency for databases, storage credentials |
| Managed databases | Convenience | Needs backups first |
| Preview environments | Review changes | Wildcard DNS, cleanup, secret exposure from forks |
| DNS challenge and wildcard certificates | Private servers | DNS provider credentials |
| Multiple replicas or servers per application | Availability | Load balancing, no local volumes |
| Highly available Control Plane | Fewer outages | Shared fan-out, connection ownership |
| Organisations | Several teams per installation | Stronger isolation than shared hosts |

Two-factor authentication and dedicated builders have the best security return and are the suggested first additions.

# Threat model

## Assets, most valuable first

1. The master key and internal CA key on the Control Plane host
2. Root-equivalent control of managed servers through agents
3. Application secrets and Git tokens
4. Application data in volumes
5. User accounts, sessions and audit records

## Trust boundaries

```mermaid
flowchart LR
  subgraph z1[Untrusted]
    net[Internet clients]
    repo[Repositories and build steps]
  end
  subgraph z2[Partly trusted]
    user[Authenticated users]
    app[Running applications]
  end
  subgraph z3[Trusted]
    cp[Control Plane]
    ag[Agent and Docker]
  end
  net -->|B1: TLS, limits| cp
  user -->|B2: session, role check| cp
  cp <-->|B3: mTLS, typed jobs| ag
  repo -->|B4: sandboxed build| ag
  app -->|B5: container boundary| ag
```

## Actors

| Actor | Assumed ability |
|---|---|
| Internet attacker | Reaches ports 443 and 7443 and any hosted application |
| Malicious or compromised member | Valid session with developer rights in one project |
| Malicious dependency | Runs code in a build or an application |
| Compromised managed server | Root on one server, including its agent key |
| Compromised Control Plane | Full control of the server process |

## Threats and controls

| ID | Threat | Controls |
|---|---|---|
| T-01 | Password guessing or credential stuffing | Rate limits, Argon2id, common-password check, uniform errors |
| T-02 | Session theft or CSRF | `__Host-` HttpOnly cookie, hashed tokens, cross-origin check, content security policy |
| T-03 | Reading or changing another project's resources | Central authorisation, project-scoped queries, composite foreign keys, generated access tests |
| T-04 | Attacker enrols a rogue server | Single-use 30-minute token tied to one server record, rate limit |
| T-05 | One agent impersonates another | Identity taken from the certificate, revocation checked for each connection |
| T-06 | Rogue Control Plane or interception | CA pin at enrolment, private CA afterwards, TLS 1.3 |
| T-07 | Command injection through Git URL, branch or paths | Strict validation twice, argument arrays, no shell, `--` separators |
| T-08 | SSRF through the Git URL | Control Plane never fetches it, HTTPS only, no redirects, egress rules |
| T-09 | Build steps reach metadata, private networks or the agent host | Dedicated network with forward and input rules |
| T-10 | Build escapes its container | Rootless BuildKit, no Docker socket, limits, prompt patching |
| T-11 | Build poisons another application's cache or image | Cache per application, containers created by image ID |
| T-12 | Resource exhaustion | Limits on CPU, memory, processes, time, workspace and logs, disk threshold |
| T-13 | Application escapes or attacks neighbours | Reduced capabilities, no new privileges, seccomp, network per project |
| T-14 | Secrets leak in logs, API, image or database dump | Envelope encryption, write-only secrets, scrubbing, BuildKit secrets |
| T-15 | Token theft by redirecting an application to a hostile host | Credential bound to host |
| T-16 | Domain hijack | Installation-wide uniqueness, DNS check, own hostname reserved |
| T-17 | Caddy configuration injection | Typed JSON, admin API on a Unix socket |
| T-18 | Log content attacks the dashboard | React escaping, only ANSI colour codes interpreted, no raw HTML |
| T-19 | A malicious agent sends oversized or false data | Message limits, results accepted only for that server's jobs, text escaped |
| T-20 | Supply-chain compromise | Pinned digests, lock files, checksums, vulnerability scans, SBOM |
| T-21 | Actions denied or hidden | Audit record in the same transaction, insert-only role |

## Residual risks

These are accepted for the MVP and shown to operators.

| Risk | Why it remains | Mitigation available |
|---|---|---|
| A container or kernel escape gives root on that server | Containers share a kernel | Put sensitive projects on separate servers |
| Rootless BuildKit runs with relaxed seccomp and AppArmor | It must create namespaces and mounts | Dedicated builder after the MVP |
| A compromised Control Plane can run containers on every server | That is its function | Local policy blocks host access and privileged containers, so the attacker still needs an escape |
| A compromised Control Plane host exposes all secrets | It must decrypt them for delivery | Keep the host separate, minimal and patched |
| A compromised server exposes the secrets of its applications | Containers need them in plain text | Revoke, then rotate |
| Builds can send source and requested secrets to public addresses | Builds need the internet | Request few build secrets, use read-only tokens |
| Applications can reach the internet and other public services | They need outbound access | Operator firewall |
| Log scrubbing misses encoded or split secrets | Only exact values are matched | Do not print secrets |

## Response to compromise

| Event | Steps |
|---|---|
| Server | Revoke it, isolate the host, rotate secrets and Git tokens used there, rebuild, enrol again |
| Member account | Disable it, review audit events, rotate secrets in its projects, review recent deployments |
| Control Plane | Take it offline, rebuild the host, restore data, replace the CA and master key, enrol all agents again, rotate every secret |

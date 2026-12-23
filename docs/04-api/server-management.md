# Server API

Paths are relative to `/api/v1`.

| Method and path | Purpose | Access |
|---|---|---|
| `GET /servers` | List servers | Admin sees all, members see those granted to their projects |
| `POST /servers` | Register and get an install command | Admin |
| `GET /servers/{id}` | Details and latest metrics | Admin, or member of a granted project |
| `PATCH /servers/{id}` | Change name or public addresses | Admin |
| `DELETE /servers/{id}` | Remove an empty server | Admin |
| `POST /servers/{id}/enrollment-tokens` | New install command, replacing unused tokens | Admin |
| `POST /servers/{id}/revoke` | Reject the agent's identity immediately | Admin |
| `GET /servers/{id}/metrics` | Metric history, with `from`, `to` and `step` | As for details |
| `GET /overview` | Dashboard counts and recent deployments the caller can see | Signed in |

Members do not see `host_info`, grants to other projects or enrolment data.

## Register

```http
POST /api/v1/servers
Content-Type: application/json

{ "name": "fra-1", "public_ipv4": "203.0.113.10" }
```

```json
{
  "server": {
    "id": "0198f3a1-5d6e-7f80-91a2-b3c4d5e6f708",
    "name": "fra-1",
    "status": "pending",
    "public_ipv4": "203.0.113.10",
    "public_ipv6": null,
    "created_at": "2026-12-23T08:30:00Z"
  },
  "enrollment": {
    "command": "curl -fsSL https://forge.example.com/install/agent.sh -o agent.sh && sudo sh agent.sh --server forge.example.com:7443 --ca-pin sha256:<pin>",
    "token": "fce_<43 characters>",
    "expires_at": "2026-12-23T09:00:00Z"
  }
}
```

The token is shown once. The installer asks for it on the terminal, so it does not enter shell history or the process list.

## Server object

```json
{
  "id": "0198f3a1-5d6e-7f80-91a2-b3c4d5e6f708",
  "name": "fra-1",
  "status": "online",
  "agent_version": "0.1.0",
  "agent_outdated": false,
  "last_seen_at": "2026-12-23T08:41:15Z",
  "metrics": {
    "sampled_at": "2026-12-23T08:41:15Z",
    "cpu_percent": 12.5,
    "memory_used_bytes": 2147483648,
    "memory_total_bytes": 8589934592,
    "disk_used_bytes": 21474836480,
    "disk_total_bytes": 85899345920
  },
  "routes_in_sync": true
}
```

## Delete and revoke

- Delete returns `resource_in_use` while applications exist, including ones whose removal is not yet confirmed.
- Revoke is for a compromised or lost server. It closes the stream and fails unfinished jobs, but cannot stop containers on a host it no longer trusts. The response reminds the administrator to rotate secrets used there.

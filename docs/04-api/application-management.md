# Project and application API

Paths are relative to `/api/v1`. Roles are defined in [authentication](authentication.md#roles).

## Projects

| Method and path | Purpose | Minimum role |
|---|---|---|
| `GET /projects`, `POST /projects` | List own projects, create | Signed in |
| `GET /projects/{id}` | Details | Viewer |
| `PATCH /projects/{id}`, `DELETE /projects/{id}` | Rename, or delete when empty | Owner |
| `GET /projects/{id}/members` | List members | Viewer |
| `PUT /projects/{id}/members/{user_id}` | Add or change role | Owner |
| `DELETE /projects/{id}/members/{user_id}` | Remove member | Owner |
| `GET /projects/{id}/servers` | Servers it may use | Viewer |
| `PUT`, `DELETE /projects/{id}/servers/{server_id}` | Grant or withdraw | Admin |
| `GET`, `POST /projects/{id}/git-credentials` | List without tokens, create | Owner |
| `DELETE /projects/{id}/git-credentials/{credential_id}` | Delete if unused | Owner |

Developers can choose a credential by name from the application form, through the `git_credentials` summary in project details.

## Applications

| Method and path | Purpose | Minimum role |
|---|---|---|
| `GET /projects/{id}/applications` | List | Viewer |
| `POST /projects/{id}/applications` | Create | Developer |
| `GET /applications/{id}` | Details | Viewer |
| `PATCH /applications/{id}` | Change settings | Developer |
| `DELETE /applications/{id}?delete_volumes=false` | Remove | Owner |
| `POST /applications/{id}/start`, `/stop`, `/restart` | Lifecycle action | Developer |
| `GET /applications/{id}/metrics` | CPU and memory history | Viewer |
| `GET /applications/{id}/env` | List variables | Developer |
| `PATCH /applications/{id}/env` | Set and remove variables | Developer |
| `GET`, `POST /applications/{id}/volumes` | List, create | Viewer, Developer |
| `DELETE /volumes/{id}` | Delete volume and data | Owner |
| `GET`, `POST /applications/{id}/domains` | List, add | Viewer, Developer |
| `POST /domains/{id}/check` | Check DNS and certificate now | Developer |
| `DELETE /domains/{id}` | Remove | Developer |

### Create

```http
POST /api/v1/projects/0198f3a1-0000-7000-8000-000000000001/applications
Content-Type: application/json

{
  "name": "Web",
  "slug": "web",
  "server_id": "0198f3a1-5d6e-7f80-91a2-b3c4d5e6f708",
  "git_url": "https://github.com/acme/web.git",
  "git_branch": "main",
  "git_credential_id": null,
  "context_dir": ".",
  "dockerfile_path": "Dockerfile",
  "container_port": 3000,
  "health_path": "/healthz",
  "memory_mb": 512,
  "cpu_millis": 1000
}
```

```json
{
  "id": "0198f3a2-7c1e-7b43-9a55-2f0c1d9e8b71",
  "project_id": "0198f3a1-0000-7000-8000-000000000001",
  "server_id": "0198f3a1-5d6e-7f80-91a2-b3c4d5e6f708",
  "name": "Web",
  "slug": "web",
  "status": "not_deployed",
  "observed_at": null,
  "active_deployment": null,
  "pending_changes": false,
  "rollout_strategy": "start_first",
  "git_url": "https://github.com/acme/web.git",
  "git_branch": "main",
  "container_port": 3000,
  "created_at": "2026-12-23T08:35:00Z"
}
```

`server_id` and `slug` cannot change. `pending_changes` is true if saved settings differ from the active deployment.

### Validation

| Field | Rule |
|---|---|
| `git_url` | `https`, a DNS host name, port 443, a path, no user information, query or fragment, at most 2048 characters |
| `git_branch` | Valid by `git check-ref-format` rules, not starting with `-`, at most 255 characters |
| `context_dir`, `dockerfile_path` | Relative, no `..`, no backslash or control characters |
| `health_path` | Starts with `/`, no whitespace, at most 1024 characters |
| `git_credential_id` | Same project, and its `host` equals the URL host |

The host check prevents a developer from pointing the application at a host they control in order to collect a stored token.

### Variables

```http
PATCH /api/v1/applications/0198f3a2-7c1e-7b43-9a55-2f0c1d9e8b71/env
Content-Type: application/json

{
  "set": [
    { "key": "LOG_LEVEL", "value": "info", "is_secret": false },
    { "key": "DATABASE_URL", "value": "postgres://…", "is_secret": true }
  ],
  "unset": ["OLD_FLAG"]
}
```

```json
{
  "items": [
    { "key": "DATABASE_URL", "is_secret": true, "available_at_build": false, "value": null },
    { "key": "LOG_LEVEL", "is_secret": false, "available_at_build": false, "value": "info" }
  ],
  "pending_changes": true
}
```

Omitted `is_secret` means true. A secret cannot be turned into a non-secret without supplying a new value. Values are limited to 32 KiB each and 256 KiB in total. `PORT` is reserved.

### Removal

Deletion returns `202`. Routes are withdrawn and the agent removes containers and images. If the server is offline, removal happens when it reconnects: the application's record is marked deleted, and the agent is sent a new removal job until it confirms. Deleting a volume while its application is running returns `resource_in_use`. See [volumes](../02-architecture/deployment-engine.md#volumes).

### Domains

```json
{ "hostname": "app.example.com" }
```

```json
{
  "id": "0198f3a4-1122-7334-8556-778899aabbcc",
  "hostname": "app.example.com",
  "status": "pending_dns",
  "expected_records": [{ "type": "A", "value": "203.0.113.10" }],
  "last_error": null
}
```

DNS is rechecked with increasing intervals from 1 minute to 1 hour. States are described in the [routing engine](../02-architecture/routing-engine.md#adding-a-domain).

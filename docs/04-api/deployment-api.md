# Deployment API

Paths are relative to `/api/v1`. States and error codes are defined in the [deployment engine](../02-architecture/deployment-engine.md).

| Method and path | Purpose | Minimum role |
|---|---|---|
| `POST /applications/{id}/deployments` | Deploy, redeploy or roll back | Developer |
| `GET /applications/{id}/deployments` | History | Viewer |
| `GET /deployments/{id}` | Details | Viewer |
| `POST /deployments/{id}/cancel` | Request cancellation | Developer |
| `GET /deployments/{id}/logs` | Stored log lines | Viewer |

## Create

```http
POST /api/v1/applications/0198f3a2-7c1e-7b43-9a55-2f0c1d9e8b71/deployments
Content-Type: application/json
Idempotency-Key: 5f0c7f9e-deploy

{ "type": "build" }
```

```http
HTTP/1.1 202 Accepted
Location: /api/v1/deployments/0198f3b0-1f2d-7c55-8e0a-6a7b8c9d0e1f

{
  "id": "0198f3b0-1f2d-7c55-8e0a-6a7b8c9d0e1f",
  "application_id": "0198f3a2-7c1e-7b43-9a55-2f0c1d9e8b71",
  "number": 8,
  "type": "build",
  "status": "queued",
  "git_branch": "main",
  "commit_sha": null,
  "source_deployment_id": null,
  "error": null,
  "can_roll_back_to": false,
  "server_online": true,
  "triggered_by": { "id": "0198f3a0-0b1c-7d2e-8f30-415263748596", "display_name": "Dev" },
  "created_at": "2026-12-23T08:40:00Z",
  "started_at": null,
  "finished_at": null
}
```

| `type` | Extra field | Fails with |
|---|---|---|
| `build` | None | `operation_in_progress` |
| `redeploy` | None | `no_active_deployment`, `image_not_available` |
| `rollback` | `source_deployment_id`, required | `image_not_available`, `validation_failed` |

If `server_online` is false the dashboard explains that the deployment will wait for up to 1 hour.

## Failed deployment

```json
{
  "status": "failed",
  "error": {
    "code": "health_check_timeout",
    "message": "GET /healthz did not return 200 to 399 within 60 seconds. Last result: connection refused on port 3000.",
    "phase": "verifying"
  }
}
```

## Cancel

Returns `202` while the agent is being asked, `200` if the deployment had not been dispatched, and `409 not_cancellable` once it is routing or finished. The outcome can still be `succeeded` if the switch happened first.

## Logs

`GET /deployments/{id}/logs?after_seq=0&limit=1000`

```json
{
  "items": [
    { "seq": 1, "stream": "system", "phase": "preparing", "logged_at": "2026-12-23T08:40:02Z", "content": "Fetching main" }
  ],
  "next_after_seq": 1,
  "complete": false,
  "truncated": false
}
```

This endpoint uses sequence numbers instead of the general cursor, so a client can load stored lines and then subscribe to `deployment.logs` from the last one without gaps or duplicates. The maximum `limit` is 1000.

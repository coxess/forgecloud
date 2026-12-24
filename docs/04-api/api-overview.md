# API overview

JSON over HTTPS at `/api/v1`. `api/openapi.yaml` is the contract, written before handlers, with Go and TypeScript types generated from it. The documents here also describe endpoints of later phases.

## Conventions

- Field names are `snake_case`, times are RFC 3339 UTC, IDs are UUIDs.
- Unknown request fields are rejected. Bodies are limited to 1 MiB.
- `PATCH` changes only the fields supplied. `null` clears an optional field.
- Creation returns `201`. Work done by an agent returns `202` with the created resource. Deletion returns `204`, or `202` if an agent must act.
- Every response has `X-Request-ID`.

Outside `/api/v1` the server also serves:

| Path | Listener | Content |
|---|---|---|
| `GET /healthz` | API | The process is up |
| `GET /readyz` | API | The database answers and is migrated, and the server is not shutting down |
| `GET /install/{file}` | API | `agent.sh`, `forgecloud-agent-linux-{amd64,arm64}` and their `.sha256` |
| `/metrics` | Metrics | Prometheus metrics |

Idempotency and the WebSocket below are not implemented yet.

## Authentication

A session cookie authenticates every endpoint except those listed as public in [authentication](authentication.md). Bearer tokens are a later feature.

## Errors

Errors follow [RFC 9457](https://www.rfc-editor.org/rfc/rfc9457) with media type `application/problem+json`.

```json
{
  "type": "about:blank",
  "title": "Unprocessable Content",
  "status": 422,
  "code": "validation_failed",
  "detail": "One or more fields are invalid.",
  "request_id": "req_7Hq2mX",
  "errors": [
    { "field": "git_url", "code": "invalid_scheme", "message": "Use an https:// URL." }
  ]
}
```

Clients should depend on `code`, not on text. Internal errors return a generic message with the request ID.

| Status | Codes |
|---|---|
| 400 | `malformed_request`, `invalid_cursor` |
| 401 | `unauthenticated`, `invalid_credentials` |
| 403 | `forbidden`, `cross_origin_request` |
| 404 | `not_found`, also used for resources the caller may not know about |
| 409 | `operation_in_progress`, `already_exists`, `resource_in_use`, `image_not_available`, `idempotency_mismatch`, `not_cancellable`, `no_active_deployment` |
| 422 | `validation_failed` |
| 429 | `rate_limited`, with `Retry-After` |
| 503 | `server_offline`, `service_unavailable` |

A deployment to an offline server is accepted and queued. `server_offline` is returned only by operations that need an immediate answer, such as a live log tail.

## Pagination

Lists accept `limit`, 50 by default and 100 at most, and an opaque `cursor`. Newest items come first.

```json
{
  "items": [],
  "next_cursor": "eyJpZCI6IjAxOThmM2EyIn0"
}
```

`next_cursor` is `null` on the last page. Totals are not returned.

## Idempotency

`POST` requests that create deployments accept an `Idempotency-Key` header of up to 64 characters. Repeating a key within 24 hours returns the original response. Using it with a different body returns `idempotency_mismatch`.

## Rate limits

Counted in memory with a token bucket.

| Scope | Limit |
|---|---|
| Login, per IP address | 10 per minute |
| Login, per email address | 5 per minute, delayed rather than locked |
| Registration and password reset, per IP address | 10 per hour |
| Changes, per user | 60 per minute |
| Reads, per user | 600 per minute |
| Deployments, per user | 20 per hour |
| Agent enrolment, per IP address | 10 per minute |

The client address comes from the bundled Caddy only. A forwarded header from any other peer is ignored.

## WebSocket

`GET /api/v1/ws` upgrades an authenticated session. The server checks that `Origin` equals the configured public URL.

```json
{ "type": "subscribe", "id": "s1", "topic": "deployment.logs", "resource_id": "0198f3b0-1f2d-7c55-8e0a-6a7b8c9d0e1f", "after_seq": 120 }
```

```json
{ "type": "event", "id": "s1", "topic": "deployment.logs", "data": { "seq": 121, "stream": "stdout", "phase": "building", "logged_at": "2026-12-23T08:30:00Z", "content": "Step 3/8" } }
```

| Topic | Data | Permission |
|---|---|---|
| `deployment.status` | Deployment summary | Read application |
| `deployment.logs` | Stored lines after `after_seq`, then live lines | Read logs |
| `application.logs` | Live container output | Read logs |
| `application.status` | Status and resource use | Read application |
| `server.status` | Status and metrics | Read server |

Other server messages are `subscribed`, `error` and `end`. Permission is checked on subscription and every 60 s, and the socket closes when the session is revoked. Limits are 20 subscriptions per socket and 5 sockets per user.

## Versioning

- Additions are made within `v1`, so clients must ignore unknown response fields and enum values.
- A breaking change needs `/api/v2`, with `v1` kept for at least 6 months after deprecation is announced.
- CI compares the OpenAPI file with the previous release and fails on breaking changes.
- The agent protocol has [its own versioning](../02-architecture/agent-protocol.md#connection-rules).

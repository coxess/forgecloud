# Agent protocol

gRPC over HTTP/2 with mutual TLS 1.3, always opened by the agent. The reasoning is in [ADR-002](architecture-decisions.md#adr-002-agents-use-grpc-with-mtls).

## Services

This is the contract to implement in `proto/agent/v1/agent.proto`. Field numbers are assigned there.

```proto
service EnrollmentService {
  rpc Enroll(EnrollRequest) returns (EnrollResponse);        // server-authenticated TLS plus token
}

service AgentService {
  rpc Connect(stream AgentMessage) returns (stream ControlMessage);
  rpc UploadLogs(stream LogBatch) returns (stream LogAck);
  rpc RenewCertificate(RenewRequest) returns (RenewResponse);
}

message AgentMessage {
  oneof body {
    Hello hello;                  // versions, job inventory, applied route generation
    Heartbeat heartbeat;
    JobAccepted job_accepted;
    JobRejected job_rejected;
    JobProgress job_progress;     // phase, commit SHA
    JobResult job_result;
    RoutesApplied routes_applied; // generation, error, certificate states
  }
}

message ControlMessage {
  oneof body {
    Welcome welcome;              // accepted protocol version, server time
    JobOffer job_offer;
    CancelJob cancel_job;
    ResultAck result_ack;
    RouteSnapshot route_snapshot; // complete desired routes
    StartLogTail start_log_tail;
    StopLogTail stop_log_tail;
    Reconnect reconnect;          // planned shutdown
  }
}

message JobOffer {
  string job_id;
  string server_id;
  google.protobuf.Timestamp not_after;
  oneof spec {
    DeploySpec deploy;
    StartSpec start;
    StopSpec stop;
    RestartSpec restart;
    RemoveApplicationSpec remove_application;
    RemoveVolumeSpec remove_volume;
  }
}
```

`UploadLogs` is a separate stream, so heavy logs have their own flow control and cannot starve heartbeats. Runtime log tails use it too, with a `tail_id` in place of a `job_id`.

Messages are limited to 4 MiB. Port 7443 also serves `Enroll`, so TLS verifies a client certificate when one is presented, and an interceptor rejects every other method without a valid one. The interceptor takes `server_id` from the certificate. A `server_id` in a message is only compared with it.

## Connection rules

- One stream per server. A newer valid stream replaces the older one.
- Keepalive pings every 30 s with a 10 s timeout. The server's enforcement policy must allow that rate.
- Reconnect with full-jitter exponential backoff from 1 s to 15 s, reset after 2 minutes of stable connection. With 60 s, [spike S-4](../10-spikes/S-4-grpc-reconnect.md) took up to 90 s to recover from a lost NAT mapping.
- NAT and firewall idle timeouts between a server and the Control Plane should be 30 s or more, well above the 15 s heartbeat.
- Revoking a server closes its stream at once and rejects its certificate on the next attempt.
- An unknown major version is refused with a clear error. Unknown fields are ignored. An unknown job type is rejected as `unsupported_job`.

## Status codes

Both sides depend on these gRPC codes.

| Situation | Code | Agent behaviour |
|---|---|---|
| Certificate missing, unknown or revoked, or server revoked | `Unauthenticated` | Stop reconnecting and report that it must be enrolled again |
| Enrolment token unknown, used or expired | `PermissionDenied` | Enrolment fails |
| Unsupported protocol major version | `FailedPrecondition` | Retry at the maximum backoff |
| Stream replaced by a newer one | `Aborted` | Reconnect with backoff |
| Control Plane cannot reach its database, or is shutting down | `Unavailable` | Reconnect with backoff |

## Job states

```mermaid
stateDiagram-v2
  [*] --> pending
  pending --> dispatched: offered
  dispatched --> running: accepted
  dispatched --> pending: no answer, offers remain
  dispatched --> failed: rejected or offers exhausted
  pending --> cancelled: user cancels
  pending --> failed: expired
  running --> succeeded: result
  running --> failed: result, deadline or lost
  running --> cancelled: agent confirms
  succeeded --> [*]
  failed --> [*]
  cancelled --> [*]
```

## Delivery and retries

Offers are delivered at least once. The agent makes them safe by recording job IDs, so an offer seen twice runs once.

| Situation | Behaviour |
|---|---|
| Offer unanswered | Offered again, 3 times at most |
| Stream drops while running | Agent continues. The job stays `running` until its deadline |
| Result unacknowledged | Agent sends it again after reconnecting |
| Agent reconnects without a job the server considers running | Job fails as `job_lost` |
| Result arrives after the deadline already failed the job | The job stays failed. If the agent reports that deployment as active, the application's active deployment is corrected and an audit entry is written |
| Image pull or Git network error | 3 attempts inside the job, with backoff |
| Build error, unhealthy container, policy refusal | No automatic retry. The user decides |

## Reconciliation on connect

```mermaid
sequenceDiagram
  participant A as Agent
  participant S as forgecloud-server
  A->>S: TLS handshake with client certificate
  S->>S: Check serial and server status
  A->>S: Hello with versions, jobs, containers, route generation
  S-->>A: Welcome
  A->>S: Unacknowledged results
  S-->>A: ResultAck for each
  S->>S: Compare jobs, fail lost ones, requeue unaccepted ones
  opt route generation differs
    S-->>A: RouteSnapshot
    A-->>S: RoutesApplied
  end
  S-->>A: Pending offers
```

# Spike S-3: Caddy reload during a traffic switch

Run on 2026-12-23 and 2026-12-24. **Result: the originally documented design fails the pass condition.** The replacement is [ADR-011](../02-architecture/architecture-decisions.md#adr-011-deployments-do-not-reload-caddy), which switches by rewriting a file that Caddy reads. It stays proposed until it is checked with Docker.

## Question

Can a deployment switch traffic by loading a new Caddy configuration? Pass condition: no failed requests under steady load.

## Setup

- Official Caddy 2.11.9 linux/arm64 binary with its checksum verified. Load generator and backends in Go 1.27.5 on the same machine.
- The machine is an Android phone running Linux under PRoot. The behaviour below carries over to servers. Timings and throughput do not.
- Code: [reload_test.go](../../test/spikes/s3caddy/reload_test.go) and [stale_test.go](../../test/spikes/s3caddy/stale_test.go), built with the `spike` tag:

  ```bash
  CADDY_BIN=/path/to/caddy go test -tags spike -v -count=1 ./test/spikes/s3caddy/
  ```

  Some of these tests fail on purpose: they assert the behaviour that a rejected design needed.

## Results

### Reload under load

48 request loops, half HTTP/1.1 and half HTTP/2, one in four lasting 2 s. Each run loaded a configuration 13 times, switching between two backends.

| Observation | Measured over 22 runs |
|---|---|
| Failures with the same load and no reload | 0 |
| Failed requests per run | 32 to 1,368, out of 27,000 to 37,000 |
| Runs with hundreds of HTTP 502 responses | 7 |
| Slowest load | 1.4 s, usually under 300 ms |

There are two separate causes.

1. **Connections cut at reload.** Every run lost some requests to `EOF` or `connection reset`, on kept-alive connections and on new ones still queued at the replaced listener. A client can retry a safe request, but not a `POST`.
2. **A connection stuck on the old configuration.** Under load, clients reconnect during a reload. An HTTP/2 connection that Caddy accepts just before the reload, and whose TLS handshake finishes after it, keeps the old configuration. Once the old backend stops, it answers 502. In one such run Caddy logged 661 `connection refused` errors for the stopped backend.

### The stuck connection, reproduced

`TestBusyConnectionKeepsOldConfiguration` opens a TCP connection, reloads, completes the handshake and then always has a request in flight. **Fifteen seconds later the connection was still served by the old backend**, while a new connection reached the new one. A `grace_period` of 3 s made no difference.

An idle connection in this state is closed shortly afterwards. A busy one has no time limit. The fallback planned for this spike, a longer drain period, therefore cannot work.

### Switching behind a stable upstream

A TCP forwarder stood in for a name whose target moves, so Caddy was never reloaded.

| Caddy upstream keep-alive | Failed requests | Completed requests |
|---|---|---|
| On | 10, `POST` answered 502 as the old backend shut down | 7,763 |
| Off | 0 | 1,895 |

The lower throughput is the cost of a new TCP connection per request, which PRoot makes unusually expensive. It has not been measured on a server.

### Switching by rewriting an upstream file

`dial` was `{file.<path>}`, and each switch replaced the file with a rename. [fileupstream_test.go](../../test/spikes/s3caddy/fileupstream_test.go) ran 5 times with 8 switches per run, under the same load, with upstream keep-alive on and off.

| Observation | Result |
|---|---|
| Failed requests | 0 in every run |
| First request after a rename, HTTP/1.1 and HTTP/2 | Served by the new backend |
| Backend stopped, name unknown, file empty or missing, with an error route | 503 |

### A shared name in DNS, simulated

[handover_test.go](../../test/spikes/s3caddy/handover_test.go) modelled the first draft of ADR-011: a fake DNS server listing the old and new backends under one name, keep-alive off, no reload. Over 8 handovers it lost requests in every run (42 to 86 in 5 runs), mostly 502 responses and connection resets. That draft was dropped. This test fails on purpose.

### Other behaviour the design relies on

| Behaviour | Result |
|---|---|
| A rejected configuration returns 400 and the previous one keeps serving | Confirmed |
| `caddy run --resume` restores the last configuration after the process is killed | Confirmed |
| The admin API on a Unix socket accepts `Host` values `127.0.0.1`, `localhost` and empty | Confirmed |
| A payload without the `admin` block moves the admin API to `127.0.0.1:2019` | Confirmed, so every payload must include it |

Caddy also [closes WebSocket connections when its configuration is reloaded](https://caddyserver.com/docs/caddyfile/directives/reverse_proxy#streaming), unless `stream_close_delay` is set. With the original design, deploying one application would have dropped the WebSockets of every application on the server. This comes from the documentation and was not tested here.

## Not tested

- HTTP/3.
- Docker: resolving a container name on the ingress network from the Caddy container, and seeing a rename through the directory mount. ADR-011 depends on both.
- The 4 s upstream idle timeout against an application that closes idle connections early.

# Spike S-4: gRPC reconnect behaviour

Run on 2026-12-24. **Result: the production timings fail the pass condition.** A lost NAT mapping on a connection that had recently flapped took up to 90 s to recover in the runs, and about 100 s with the longest backoff draw. Lowering the maximum backoff from 60 s to 15 s passed every scenario it was tried on. It was not tried on all of them, and it does not address a NAT idle timeout shorter than the heartbeat.

## Question

After a network fault or a Control Plane outage, does the agent stream recover by itself? Pass condition: **the agent reconnects within 60 s in every case**, counted from the moment the network and the Control Plane work again.

## Setup

- The real agent connection code with `connection.DefaultTimings()`: heartbeat 15 s, client keepalive 30 s with 10 s timeout, full-jitter backoff from 1 s to 60 s, reset after 2 min connected.
- The real agent gateway over TLS on loopback, with in-memory stores in place of a database. Silent servers are swept every 15 s and count as offline after 45 s.
- A TCP proxy between them injects the faults.
- Go 1.27.5, on an Android phone running Linux under PRoot.
- Code: [test/spikes/s4reconnect](../../test/spikes/s4reconnect/), built with the `spike` tag. The run takes about 15 min:

  ```bash
  CGO_ENABLED=0 go test -tags spike -count=2 -parallel 64 -timeout 60m ./test/spikes/s4reconnect/
  ```

  The tests report times and do not fail when 60 s is exceeded. The summary table marks it.

## Results

Times are median and maximum. "From fault" counts from the moment of the fault until the server receives heartbeats again. "After repair" counts from the end of the fault, and is what the pass condition measures. For instant faults the two are equal.

### Production timings

| Fault | Runs | Agent gives up, median / max | From fault, median / max | After repair, median / max | Within 60 s |
|---|---|---|---|---|---|
| Connection reset | 20 | 0.01 / 0.07 s | 0.59 / 1.20 s | 0.59 / 1.20 s | Pass |
| Clean close | 20 | 0.01 / 0.04 s | 0.61 / 1.12 s | 0.61 / 1.12 s | Pass |
| Control Plane restart, no downtime | 20 | 0.01 / 0.04 s | 0.37 / 2.56 s | 0.36 / 2.55 s | Pass |
| NAT mapping lost, stable connection | 16 | 33.6 / 39.8 s | 34.4 / 41.0 s | 34.4 / 41.0 s | Pass |
| Blackhole 20 s | 10 | stream survived | 20.0 / 20.2 s | 0.01 / 0.15 s | Pass |
| Blackhole 60 s | 10 | 32.6 / 39.5 s | 60.1 / 62.2 s | 0.06 / 2.19 s | Pass |
| Blackhole 180 s | 10 | 32.5 / 39.6 s | 180 / 221 s | 0.41 / 40.6 s | Pass |
| Blackhole 300 s | 10 | 32.6 / 39.6 s | 313 / 333 s | 13.3 / 33.3 s | Pass |
| Control Plane down 30 s | 10 | 0.01 / 0.12 s | 54 / 81 s | 23.9 / 51.4 s | Pass |
| Control Plane down 90 s | 10 | 0.01 / 0.14 s | 107 / 125 s | 17.1 / 34.8 s | Pass, see below |
| Control Plane down 180 s | 10 | 0.00 / 0.10 s | 196 / 213 s | 15.9 / 32.6 s | Pass, see below |
| **NAT mapping lost after 6 quick resets** | 16 | 33.5 / 40.2 s | 62.8 / 90.2 s | 62.8 / 90.2 s | **Fail** |
| **The same, longest backoff draw** | 4 | 39.5 / 39.6 s | 99.7 / 99.8 s | 99.7 / 99.8 s | **Fail** |

### Maximum backoff of 15 s

| Fault | Runs | After repair, median / max | Within 60 s |
|---|---|---|---|
| NAT mapping lost after 6 quick resets | 16 | 42.2 / 52.0 s | Pass |
| The same, longest backoff draw | 4 | 54.6 / 54.7 s | Pass |
| Control Plane down 90 s | 10 | 4.1 / 7.1 s | Pass |
| Blackhole 180 s | 10 | 9.2 / 18.0 s | Pass |

### Why it can exceed 60 s

Two delays add up when the fault is silent.

1. **Noticing.** The agent gave up a dead stream 25 to 40 s after the fault. The later the fault falls after a heartbeat, the sooner it is noticed: the measured time was close to 40 s minus the age of the last heartbeat.
2. **Waiting.** The agent then sleeps for a random time up to the current backoff ceiling. The ceiling only resets after a connection has lasted 2 min, so after several short-lived connections it is 60 s.

The worst case is therefore about 40 s + 60 s. With a 15 s maximum it is about 40 s + 15 s, which leaves only about 5 s of margin.

Outages also sit at the edge, although no run failed. When the network or Control Plane returns just after a 60 s sleep has started, recovery takes 60 s plus the time to connect. This follows from the code and was not observed: the slowest outage run took 51.4 s after repair.

### NAT idle timeout

The proxy also forgot any connection that carried nothing for a set time. Each case was watched for 5 min, 6 times.

| Idle timeout | Reconnects per run | Longest silence between heartbeats | Server shown offline |
|---|---|---|---|
| 20 s | 0 in 5 runs, 1 in 1 run | 15.1 to 41.1 s | Never |
| 10 s | 6 or 7 | 45.6 to **71.2 s** | 0 to 2 times per run |

A timeout shorter than the 15 s heartbeat makes the stream unusable: it is dropped again and again, and each drop takes a keepalive timeout to notice. One run went 71 s without a heartbeat. The 15 s backoff was not measured here, and it would not stop the drops.

The outliers in the 20 s row appeared during the full run, with all fault tests in parallel. Running the 20 s case again on its own, 6 times, gave no reconnect and a longest silence of 15.2 to 16.0 s. Scheduling delays under load on the phone are the likely cause, but that was not verified.

### Offline status

A server is shown offline 45 to 60 s after its last heartbeat, so a single lost mapping often shows as offline before the agent is back.

A Control Plane restart after an outage also showed servers as offline: 5 of 10 runs with 30 s down, 6 of 10 with 90 s and 5 of 10 with 180 s. The first sweep runs 15 s after the start, while agents can still be sleeping for up to 60 s. With a 15 s maximum, the 10 runs with 90 s down never showed offline.

## Proposed tuning

Items 1 and 3 have since been applied to the code and the agent protocol.

1. Set `BackoffMax` to **15 s** in `DefaultTimings` (`internal/agent/connection/client.go`), and update the [agent protocol](../02-architecture/agent-protocol.md), which says 60 s. The cost is more dial attempts during an outage: on average one per agent every 7.5 s at the ceiling. That load has not been tested with many agents.
2. For more margin than 5 s, shorten the client keepalive. The gateway rejects pings more frequent than every 20 s, so both sides would need to change. Not measured.
3. Document that NAT or firewall idle timeouts must be longer than the 15 s heartbeat, with some margin for scheduling delays, for example 30 s or more.

## Limits

- **The network faults are simulated** by a proxy that works on byte streams over loopback. It cannot lose single packets or add latency, and TCP retransmission, TCP keepalive and lost SYN packets are not modelled. During a blackhole a new TCP connection still opens and then stalls.
- **One phone under PRoot.** Fault runs ran in parallel on it. The timings are dominated by protocol timers, but they were not repeated on a server.
- One agent per Control Plane. Many agents reconnecting at once was not tested.
- In-memory stores, so database recovery after a restart is not included.
- DNS failures, address changes and certificate renewal during an outage were not tested.
- 4 to 20 runs per scenario. The maxima are the largest values seen, not bounds.

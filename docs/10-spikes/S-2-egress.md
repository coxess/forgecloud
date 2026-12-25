# Spike S-2: egress rules of the build network

Run on 2026-12-25. **Result: passes on Ubuntu 24.04, amd64 and arm64, with Docker 28 and its iptables backend.** Debian 13 and Docker 29 have not been tried.

## Question

Can a fetch or build container reach a public Git host and none of the denied ranges, including the host itself?

## Setup

- The same runners as [S-1](S-1-rootless-build.md), iptables 1.8.10 (nf_tables).
- Code: [spike_test.go](../../test/spikes/s2egress/spike_test.go). Every denied target that exists without the rules is first reached from Docker's default bridge, so that a failure to connect afterwards means something.

## Results

[Run 51701726027](https://github.com/coxess/forgecloud/actions/runs/51701726027) passed on both architectures, as did run [51700200643](https://github.com/coxess/forgecloud/actions/runs/51700200643).

From the build network, with the rules installed, after a Docker restart and from a `RUN` step of a real build:

| Target | Result |
|---|---|
| `github.com` ports 80 and 443, DNS to 1.1.1.1 | Reached |
| Host: its own address, `docker0`, the build bridge | Blocked |
| Another container, a published port through NAT | Blocked |
| Cloud metadata `169.254.169.254`, Azure `168.63.129.16` | Blocked |
| Port 22 of a public host, DNS to 8.8.8.8 | Blocked |

Application networks: the host and the metadata service are blocked, the Internet is reachable, and a connection opened by the host to the application gets its reply.

In run 51701812142 the arm64 job stopped before probing, because something on the runner already held port 443. The test now accepts that.

## Not covered

- IPv6. The networks are IPv4 only and IPv6 is disabled in build containers, but no probe tries it.
- DNS rebinding with a name that resolves to a private address. The rules match addresses, which the probes cover.

# Routing engine

Each managed server runs one Caddy container, managed by the agent. It publishes ports 80 and 443 and is the only managed container with published ports.

## Networks

```mermaid
flowchart LR
  net[Internet] --> caddy[Caddy]
  subgraph pa[Project A network]
    a1[web]
    a2[api]
  end
  subgraph pb[Project B network]
    b1[site]
  end
  caddy --> a1
  caddy --> a2
  caddy --> b1
  a1 <--> a2
```

Each project has one bridge network per server. Applications in a project reach each other through the alias `<application slug>:<port>`. Different projects have no shared network. Caddy joins every project network that has an application, and reaches containers by their unique names through Docker's DNS, so an address change after a restart does no harm.

The agent allocates `/26` subnets from a configurable pool, `10.213.0.0/16` by default, and skips any overlapping an existing route. Relying on Docker's default pools would limit a server to a small number of networks.

## Route snapshots

A change to a domain increments the server's `routes_generation`. The Control Plane sends the complete list:

```json
{
  "generation": 42,
  "acme_email": "ops@example.com",
  "routes": [
    { "hostname": "app.example.com", "application_id": "0198f3a2-7c1e-7b43-9a55-2f0c1d9e8b71", "port": 3000 }
  ]
}
```

A route names an application, not a container. The agent finds the active container in its own state, so deployments can switch traffic without the Control Plane. The agent ignores a generation older than the one it has.

## Applying configuration

1. Render complete Caddy JSON from the snapshot and local active deployments.
2. Include the Unix socket admin address and persistent storage in every payload. Omitting the admin setting would return the admin API to its default TCP address.
3. Send it to `POST /load` over the Unix socket. Caddy keeps the previous configuration if the new one fails.
4. Persist the generation and report `RoutesApplied`.

All loads go through one goroutine in the agent, so they cannot race. Caddy runs with `--resume`, so it restores its last configuration after a reboot even if the agent is down. The agent loads the configuration again whenever it or Caddy starts.

Hostnames are inserted as JSON values by typed Go structures. Users cannot supply Caddy configuration.

Requests for an application with no running container get 503. Unknown hostnames get no certificate and no route.

## Adding a domain

```mermaid
stateDiagram-v2
  [*] --> pending_dns
  pending_dns --> provisioning: DNS points to server
  provisioning --> active: valid certificate served
  provisioning --> error: no certificate after 15 minutes
  error --> provisioning: check again
  active --> error: certificate invalid or expired
  active --> [*]: removed
```

1. Validate and normalise the hostname to lower-case ASCII. Reject wildcards, IP addresses, single labels and the Control Plane's own hostname.
2. Hostnames are unique across the installation, so one project cannot take another's domain.
3. The Control Plane resolves A and AAAA records through its configured resolver. Every answer must match the server's registered public addresses. It makes no HTTP request to the domain.
4. Only then does the domain enter the snapshot. This avoids wasting certificate attempts, which certificate authorities rate limit.
5. The agent makes a local TLS connection with that server name and reports whether a trusted, unexpired certificate is served.

A stray AAAA record is a common cause of failed validation, so the error lists each unexpected address. Users behind a DNS proxy such as a CDN must turn proxying off, because its addresses do not match. That limitation is accepted for the MVP.

## TLS

- Caddy obtains and renews certificates with HTTP and TLS-ALPN challenges, and redirects HTTP to HTTPS.
- On-demand TLS is off. Only domains in the snapshot get certificates.
- Certificates and the ACME account live in a persistent volume. Losing it causes re-issuance, which can hit rate limits.
- Test environments must use a staging or local CA.

## Forwarded headers

Caddy sets `X-Forwarded-For`, `X-Forwarded-Proto` and `X-Forwarded-Host`. No upstream proxy is trusted, so client-supplied values are not believed.

# Repository structure

One repository, one Go module and one web application, so protocol and API changes land together.

Entries marked (planned) do not exist yet.

```text
forgecloud/
├── api/openapi.yaml            HTTP contract
├── proto/agent/v1/agent.proto  Agent contract
├── cmd/
│   ├── forgecloud-server/      Wiring and subcommands only
│   └── forgecloud-agent/
├── internal/
│   ├── server/                 Control Plane modules
│   │   ├── identity/  authz/  servers/  gateway/  ca/
│   │   ├── telemetry/  secrets/  audit/  ratelimit/
│   │   ├── database/  apperr/  httpapi/
│   │   ├── servertest/         In-memory stores for tests
│   │   └── projects/  apps/  deployments/  routing/  jobs/  (planned)
│   ├── agent/
│   │   ├── connection/         Enrolment, stream, renewal
│   │   ├── jobs/               Journal, later execution
│   │   ├── policy/             Local validation
│   │   ├── dockerx/            Only package importing the Moby client
│   │   ├── metrics/  atomicfile/
│   │   ├── agenttest/          Fake Control Plane for tests
│   │   └── build/  deploy/  proxy/  firewall/  logs/  (planned)
│   ├── archtest/               Import rules, as a test
│   ├── gen/                    Generated protobuf, OpenAPI and SQL code
│   └── shared/                 Used by both: config, logging, pki, secret, version
├── db/
│   ├── migrations/             Embedded into the server
│   ├── queries/                sqlc input, one file per area
│   └── sqlc.yaml
├── web/                        Next.js application, with mock/ API
├── deploy/
│   ├── install/                Agent installer, systemd unit, binary build script
│   ├── compose/                Production Compose file and Caddy configuration (planned)
│   └── images/                 Dockerfiles, including the Git helper (planned)
├── scripts/                    Code generation, dev setup and test database
├── test/
│   ├── integration/            Real agent connection against the real gateway
│   ├── spikes/                 Throwaway experiments
│   └── e2e/  fixtures/apps/    (planned)
├── docs/
├── Taskfile.yml
└── go.mod
```

## Import rules

Enforced by `internal/archtest`, which runs with `go test`:

- `internal/server` and `internal/agent` never import each other.
- `internal/shared` imports neither.
- Only `dockerx` imports `github.com/moby/moby/*`. Nothing imports `github.com/docker/docker`.
- Only a module's own store file uses its generated queries.
- `httpapi` does not import the database package.

Generated code is committed, and CI fails if regenerating it changes anything.

## Web application

```text
web/src/
├── app/          Routes and layouts
├── features/     auth, overview, servers, later projects, applications, deployments, admin
├── components/   Shared UI, including shadcn/ui
├── lib/          Generated API types and client, security, formatting, later WebSocket
└── proxy.ts      Content security policy with a nonce per request
```

The dashboard is a client of the public API with no private endpoints and no business logic in Next.js. TanStack Query holds server state. Zustand is added only if shared client state appears that URL parameters and React state cannot hold. The production image uses Next.js standalone output.

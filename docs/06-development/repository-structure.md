# Repository structure

One repository, one Go module and one web application, so protocol and API changes land together.

```text
forgecloud/
├── api/openapi.yaml            HTTP contract
├── proto/agent/v1/agent.proto  Agent contract
├── cmd/
│   ├── forgecloud-server/      Wiring and subcommands only
│   └── forgecloud-agent/
├── internal/
│   ├── server/                 Control Plane modules
│   │   ├── identity/  authz/  servers/  projects/  apps/
│   │   ├── deployments/  routing/  jobs/  gateway/
│   │   ├── telemetry/  secrets/  audit/
│   │   └── httpapi/
│   ├── agent/
│   │   ├── connection/         Enrolment, stream, renewal
│   │   ├── jobs/               Journal and execution
│   │   ├── policy/             Local validation
│   │   ├── dockerx/            Only package importing the Moby client
│   │   ├── build/  deploy/  proxy/  firewall/
│   │   └── metrics/  logs/
│   ├── gen/                    Generated protobuf and OpenAPI code
│   └── shared/                 Small helpers used by both: config, logging, validation, pki
├── db/
│   ├── migrations/
│   ├── queries/                sqlc input, one file per module
│   └── sqlc.yaml
├── web/                        Next.js application
├── deploy/
│   ├── compose/                Production Compose file and Caddy configuration
│   ├── install/                Agent and Control Plane installers
│   └── images/                 Dockerfiles, including the Git helper
├── test/
│   ├── integration/  e2e/
│   └── fixtures/apps/          Sample applications
├── docs/
├── Taskfile.yml
└── go.mod
```

## Import rules

Enforced by a linter in CI:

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
├── features/     servers, projects, applications, deployments, admin
├── components/   Shared UI, including shadcn/ui
└── lib/          Generated API client, WebSocket client, formatting
```

The dashboard is a client of the public API with no private endpoints and no business logic in Next.js. TanStack Query holds server state. Zustand is added only if shared client state appears that URL parameters and React state cannot hold. The production image uses Next.js standalone output.

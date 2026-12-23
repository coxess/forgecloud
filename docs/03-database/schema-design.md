# Schema design

PostgreSQL 18. The SQL below is the reference for the first migrations. It is documentation, not a migration file.

## Conventions

- Primary keys are `uuid` from `uuidv7()`, which keeps inserts roughly ordered. High-volume tables use natural composite keys.
- Times are `timestamptz` in UTC. Status values are `text` with `CHECK` constraints, which are easier to change than enum types.
- Foreign keys restrict deletion unless stated. History survives because servers, projects and applications are soft-deleted with `deleted_at`.
- Encrypted columns end in `_enc` and use the envelope in [secrets management](../05-security/secrets-management.md).

## Identity

```sql
CREATE TABLE users (
  id uuid PRIMARY KEY DEFAULT uuidv7(),
  email text NOT NULL,
  display_name text NOT NULL,
  password_hash text NOT NULL,
  instance_role text NOT NULL CHECK (instance_role IN ('admin', 'member')),
  disabled_at timestamptz,
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX users_email_key ON users (lower(email));

CREATE TABLE sessions (
  id uuid PRIMARY KEY DEFAULT uuidv7(),
  user_id uuid NOT NULL REFERENCES users ON DELETE CASCADE,
  token_hash bytea NOT NULL UNIQUE,
  ip inet,
  user_agent text,
  created_at timestamptz NOT NULL DEFAULT now(),
  last_seen_at timestamptz NOT NULL DEFAULT now(),
  expires_at timestamptz NOT NULL
);
CREATE INDEX sessions_user_idx ON sessions (user_id);
CREATE INDEX sessions_expiry_idx ON sessions (expires_at);

-- Bootstrap, invitation and password reset tokens
CREATE TABLE user_tokens (
  id uuid PRIMARY KEY DEFAULT uuidv7(),
  purpose text NOT NULL CHECK (purpose IN ('bootstrap', 'invitation', 'password_reset')),
  token_hash bytea NOT NULL UNIQUE,
  email text,
  user_id uuid REFERENCES users ON DELETE CASCADE,
  instance_role text CHECK (instance_role IN ('admin', 'member')),
  created_by uuid REFERENCES users,
  expires_at timestamptz NOT NULL,
  used_at timestamptz,
  created_at timestamptz NOT NULL DEFAULT now()
);
```

## Servers

```sql
CREATE TABLE servers (
  id uuid PRIMARY KEY DEFAULT uuidv7(),
  name text NOT NULL,
  public_ipv4 inet,
  public_ipv6 inet,
  status text NOT NULL DEFAULT 'pending'
    CHECK (status IN ('pending', 'online', 'offline', 'revoked')),
  agent_version text,
  host_info jsonb NOT NULL DEFAULT '{}',
  last_seen_at timestamptz,
  routes_generation bigint NOT NULL DEFAULT 0,
  routes_applied_generation bigint NOT NULL DEFAULT 0,
  routes_error text,
  created_by uuid NOT NULL REFERENCES users,
  created_at timestamptz NOT NULL DEFAULT now(),
  deleted_at timestamptz,
  CHECK (public_ipv4 IS NOT NULL OR public_ipv6 IS NOT NULL)
);
CREATE UNIQUE INDEX servers_name_key ON servers (lower(name)) WHERE deleted_at IS NULL;

CREATE TABLE server_enrollment_tokens (
  id uuid PRIMARY KEY DEFAULT uuidv7(),
  server_id uuid NOT NULL REFERENCES servers ON DELETE CASCADE,
  token_hash bytea NOT NULL UNIQUE,
  expires_at timestamptz NOT NULL,
  used_at timestamptz,
  created_by uuid NOT NULL REFERENCES users,
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX server_enrollment_tokens_server_idx ON server_enrollment_tokens (server_id);

CREATE TABLE agent_certificates (
  serial text PRIMARY KEY,
  server_id uuid NOT NULL REFERENCES servers ON DELETE CASCADE,
  public_key_sha256 bytea NOT NULL,
  not_after timestamptz NOT NULL,
  revoked_at timestamptz,
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX agent_certificates_server_idx ON agent_certificates (server_id);
```

## Projects and applications

```sql
CREATE TABLE projects (
  id uuid PRIMARY KEY DEFAULT uuidv7(),
  name text NOT NULL,
  slug text NOT NULL CHECK (slug ~ '^[a-z0-9]([a-z0-9-]{0,38}[a-z0-9])?$'),
  created_by uuid NOT NULL REFERENCES users,
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now(),
  deleted_at timestamptz
);
CREATE UNIQUE INDEX projects_slug_key ON projects (slug) WHERE deleted_at IS NULL;

CREATE TABLE project_members (
  project_id uuid NOT NULL REFERENCES projects ON DELETE CASCADE,
  user_id uuid NOT NULL REFERENCES users ON DELETE CASCADE,
  role text NOT NULL CHECK (role IN ('owner', 'developer', 'viewer')),
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (project_id, user_id)
);
CREATE INDEX project_members_user_idx ON project_members (user_id);

-- Servers an administrator allows a project to deploy to
CREATE TABLE project_servers (
  project_id uuid NOT NULL REFERENCES projects ON DELETE CASCADE,
  server_id uuid NOT NULL REFERENCES servers ON DELETE CASCADE,
  granted_by uuid NOT NULL REFERENCES users,
  created_at timestamptz NOT NULL DEFAULT now(),
  revoked_at timestamptz,
  PRIMARY KEY (project_id, server_id)
);
CREATE INDEX project_servers_server_idx ON project_servers (server_id);

CREATE TABLE git_credentials (
  id uuid PRIMARY KEY DEFAULT uuidv7(),
  project_id uuid NOT NULL REFERENCES projects,
  name text NOT NULL,
  host text NOT NULL,
  username text NOT NULL,
  token_enc bytea NOT NULL,
  created_by uuid NOT NULL REFERENCES users,
  created_at timestamptz NOT NULL DEFAULT now(),
  UNIQUE (project_id, name),
  UNIQUE (project_id, id)
);

CREATE TABLE applications (
  id uuid PRIMARY KEY DEFAULT uuidv7(),
  project_id uuid NOT NULL,
  server_id uuid NOT NULL,
  name text NOT NULL,
  slug text NOT NULL CHECK (slug ~ '^[a-z0-9]([a-z0-9-]{0,38}[a-z0-9])?$'),
  git_url text NOT NULL,
  git_branch text NOT NULL,
  git_credential_id uuid,
  context_dir text NOT NULL DEFAULT '.',
  dockerfile_path text NOT NULL DEFAULT 'Dockerfile',
  container_port integer NOT NULL CHECK (container_port BETWEEN 1 AND 65535),
  health_path text,
  health_timeout_seconds integer NOT NULL DEFAULT 60
    CHECK (health_timeout_seconds BETWEEN 5 AND 600),
  memory_mb integer NOT NULL DEFAULT 512 CHECK (memory_mb >= 32),
  cpu_millis integer NOT NULL DEFAULT 1000 CHECK (cpu_millis >= 50),
  observed_status text NOT NULL DEFAULT 'not_deployed'
    CHECK (observed_status IN ('not_deployed', 'running', 'unhealthy', 'crashed', 'stopped')),
  observed_at timestamptz,
  config_version bigint NOT NULL DEFAULT 1,
  active_deployment_id uuid,
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now(),
  deleted_at timestamptz,
  FOREIGN KEY (project_id, server_id) REFERENCES project_servers (project_id, server_id),
  FOREIGN KEY (project_id, git_credential_id) REFERENCES git_credentials (project_id, id)
);
CREATE UNIQUE INDEX applications_slug_key ON applications (project_id, slug) WHERE deleted_at IS NULL;
CREATE INDEX applications_server_idx ON applications (server_id);

CREATE TABLE application_env_vars (
  application_id uuid NOT NULL REFERENCES applications ON DELETE CASCADE,
  key text NOT NULL CHECK (key ~ '^[A-Za-z_][A-Za-z0-9_]{0,127}$'),
  value_enc bytea NOT NULL,
  is_secret boolean NOT NULL DEFAULT true,
  available_at_build boolean NOT NULL DEFAULT false,
  updated_by uuid NOT NULL REFERENCES users,
  updated_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (application_id, key)
);

CREATE TABLE volumes (
  id uuid PRIMARY KEY DEFAULT uuidv7(),
  application_id uuid NOT NULL REFERENCES applications,
  name text NOT NULL,
  mount_path text NOT NULL CHECK (mount_path ~ '^/.+'),
  created_at timestamptz NOT NULL DEFAULT now(),
  deleted_at timestamptz
);
CREATE UNIQUE INDEX volumes_name_key ON volumes (application_id, name) WHERE deleted_at IS NULL;
CREATE UNIQUE INDEX volumes_path_key ON volumes (application_id, mount_path) WHERE deleted_at IS NULL;

CREATE TABLE domains (
  id uuid PRIMARY KEY DEFAULT uuidv7(),
  application_id uuid NOT NULL REFERENCES applications,
  hostname text NOT NULL UNIQUE CHECK (hostname = lower(hostname)),
  status text NOT NULL DEFAULT 'pending_dns'
    CHECK (status IN ('pending_dns', 'provisioning', 'active', 'error')),
  last_error text,
  checked_at timestamptz,
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX domains_application_idx ON domains (application_id);
```

The composite foreign keys make the database itself refuse an application that uses another project's credential or a server its project was never granted. Withdrawing a grant sets `revoked_at`, because old application rows may still refer to it. The service refuses withdrawal while live applications use the server, and checks for an unrevoked grant when creating applications and deployments. Domain rows are deleted with their application, which frees the hostname.

## Deployments and jobs

```sql
CREATE TABLE deployments (
  id uuid PRIMARY KEY DEFAULT uuidv7(),
  application_id uuid NOT NULL REFERENCES applications,
  number integer NOT NULL,
  type text NOT NULL CHECK (type IN ('build', 'redeploy', 'rollback')),
  status text NOT NULL DEFAULT 'queued' CHECK (status IN
    ('queued', 'preparing', 'building', 'starting', 'verifying', 'routing',
     'succeeded', 'failed', 'cancelled')),
  source_deployment_id uuid REFERENCES deployments,
  git_branch text NOT NULL,
  commit_sha text,
  image_id text,
  image_retained boolean NOT NULL DEFAULT false,
  settings jsonb NOT NULL,
  env_enc bytea NOT NULL,
  config_version bigint NOT NULL,
  error_code text,
  error_message text,
  log_bytes bigint NOT NULL DEFAULT 0,
  log_truncated boolean NOT NULL DEFAULT false,
  triggered_by uuid NOT NULL REFERENCES users,
  created_at timestamptz NOT NULL DEFAULT now(),
  started_at timestamptz,
  finished_at timestamptz,
  UNIQUE (application_id, number),
  UNIQUE (application_id, id),
  CHECK (type = 'build' OR source_deployment_id IS NOT NULL)
);

ALTER TABLE applications
  ADD FOREIGN KEY (id, active_deployment_id) REFERENCES deployments (application_id, id);

CREATE TABLE deployment_logs (
  deployment_id uuid NOT NULL REFERENCES deployments ON DELETE CASCADE,
  seq bigint NOT NULL,
  stream text NOT NULL CHECK (stream IN ('system', 'stdout', 'stderr')),
  phase text NOT NULL,
  logged_at timestamptz NOT NULL,
  content text NOT NULL,
  PRIMARY KEY (deployment_id, seq)
);

CREATE TABLE jobs (
  id uuid PRIMARY KEY DEFAULT uuidv7(),
  server_id uuid NOT NULL REFERENCES servers,
  application_id uuid REFERENCES applications,
  deployment_id uuid UNIQUE REFERENCES deployments,
  type text NOT NULL CHECK (type IN
    ('deploy', 'start', 'stop', 'restart', 'remove_application', 'remove_volume')),
  status text NOT NULL DEFAULT 'pending' CHECK (status IN
    ('pending', 'dispatched', 'running', 'succeeded', 'failed', 'cancelled')),
  params jsonb NOT NULL DEFAULT '{}',
  offer_count integer NOT NULL DEFAULT 0,
  cancel_requested_at timestamptz,
  not_after timestamptz NOT NULL,
  error_code text,
  error_message text,
  requested_by uuid REFERENCES users,
  created_at timestamptz NOT NULL DEFAULT now(),
  dispatched_at timestamptz,
  started_at timestamptz,
  finished_at timestamptz,
  CHECK ((type = 'deploy') = (deployment_id IS NOT NULL))
);
CREATE INDEX jobs_dispatch_idx ON jobs (server_id, created_at) WHERE status = 'pending';
CREATE INDEX jobs_deadline_idx ON jobs (not_after) WHERE status IN ('pending', 'dispatched', 'running');
CREATE UNIQUE INDEX jobs_one_active_per_application ON jobs (application_id)
  WHERE status IN ('pending', 'dispatched', 'running');
```

`jobs.params` never contains secrets. The gateway decrypts what a job needs just before sending it.

`not_after` starts as the queue deadline: 1 hour for deployments and 5 minutes for light jobs. Acceptance moves it to the execution deadline: 45 minutes and 5 minutes respectively.

## Metrics, audit and idempotency

```sql
CREATE TABLE server_metrics (
  server_id uuid NOT NULL REFERENCES servers ON DELETE CASCADE,
  sampled_at timestamptz NOT NULL,
  cpu_percent real NOT NULL,
  memory_used_bytes bigint NOT NULL,
  memory_total_bytes bigint NOT NULL,
  disk_used_bytes bigint NOT NULL,
  disk_total_bytes bigint NOT NULL,
  PRIMARY KEY (server_id, sampled_at)
);
CREATE INDEX server_metrics_time_idx ON server_metrics USING brin (sampled_at);

CREATE TABLE application_metrics (
  application_id uuid NOT NULL REFERENCES applications ON DELETE CASCADE,
  sampled_at timestamptz NOT NULL,
  cpu_percent real NOT NULL,
  memory_used_bytes bigint NOT NULL,
  PRIMARY KEY (application_id, sampled_at)
);
CREATE INDEX application_metrics_time_idx ON application_metrics USING brin (sampled_at);

CREATE TABLE audit_events (
  id uuid PRIMARY KEY DEFAULT uuidv7(),
  occurred_at timestamptz NOT NULL DEFAULT now(),
  actor_type text NOT NULL CHECK (actor_type IN ('user', 'agent', 'system')),
  actor_id uuid,
  action text NOT NULL,
  target_type text NOT NULL,
  target_id uuid,
  project_id uuid,
  outcome text NOT NULL CHECK (outcome IN ('success', 'denied', 'failure')),
  ip inet,
  request_id text,
  details jsonb NOT NULL DEFAULT '{}'
);
CREATE INDEX audit_events_project_idx ON audit_events (project_id, id DESC);
CREATE INDEX audit_events_actor_idx ON audit_events (actor_id, id DESC);

CREATE TABLE idempotency_keys (
  user_id uuid NOT NULL REFERENCES users ON DELETE CASCADE,
  key text NOT NULL,
  request_hash bytea NOT NULL,
  response_status integer NOT NULL,
  response_body jsonb NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (user_id, key)
);
```

`audit_events` has no foreign keys, so records outlive their subjects. The application's database role has only `INSERT` and `SELECT` on it.

## Indexing

Indexes exist for known queries. Foreign key columns are indexed where parents are deleted or children listed. Lists page by primary key, so `UNIQUE (application_id, number)` serves deployment history. Metrics use a time-range index because retention deletes by time across all owners.

Expected volume: 20 servers and 200 applications sampled each minute for 7 days is about 2.2 million metric rows. This does not need partitioning.

## Retention

| Data | Kept |
|---|---|
| Metrics | 7 days |
| Deployment logs | 30 days, and always for the 5 latest deployments per application |
| Audit events | 365 days, removed through a `SECURITY DEFINER` function that can delete only older rows |
| Idempotency keys | 24 hours |
| Expired sessions and tokens | 7 days after expiry |
| Soft-deleted applications | Purged with their deployments after 30 days, once the agent has confirmed removal and no volume remains |

## Data isolation

There are two isolation layers:

1. `authz.Authorize` runs before any service method.
2. Queries for project-owned data take `project_id` and filter on it, so a wrong ID returns nothing. Foreign resources return 404, not 403.

Row-level security is not used. The server uses one database role and would have to set the user on every pooled connection, which adds a subtle failure mode. A generated test calls every project endpoint as a non-member and expects 404.

## Migrations

- goose SQL migrations, numbered, embedded in the binary and run by `forgecloud-server migrate` as a separate step before `serve`.
- goose's PostgreSQL session locking prevents concurrent runs.
- `serve` refuses to start if the schema version is not the one it expects.
- Released migrations are never edited. Rollback in production means restoring a backup or writing a forward fix, so down migrations exist for development only.
- Destructive changes take two releases: stop using the column, then drop it.
- CI migrates from empty and from the previous release with sample data.

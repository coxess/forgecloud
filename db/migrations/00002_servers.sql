-- Source of truth: docs/03-database/schema-design.md
-- +goose Up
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

-- +goose Down
DROP TABLE agent_certificates;
DROP TABLE server_enrollment_tokens;
DROP TABLE servers;

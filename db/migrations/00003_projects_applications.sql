-- Source of truth: docs/03-database/schema-design.md
-- +goose Up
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

-- +goose Down
DROP TABLE domains;
DROP TABLE volumes;
DROP TABLE application_env_vars;
DROP TABLE applications;
DROP TABLE git_credentials;
DROP TABLE project_servers;
DROP TABLE project_members;
DROP TABLE projects;

-- Source of truth: docs/03-database/schema-design.md
-- +goose Up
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

-- +goose Down
ALTER TABLE applications DROP CONSTRAINT applications_id_active_deployment_id_fkey;
DROP TABLE jobs;
DROP TABLE deployment_logs;
DROP TABLE deployments;

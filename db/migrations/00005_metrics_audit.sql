-- Source of truth: docs/03-database/schema-design.md
-- +goose Up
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

-- Retention removes old audit rows through this function only, so the
-- application role needs no DELETE privilege on audit_events.
-- +goose StatementBegin
CREATE FUNCTION purge_audit_events(older_than interval) RETURNS bigint
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  removed bigint;
BEGIN
  IF older_than < interval '365 days' THEN
    RAISE EXCEPTION 'audit events are kept for at least 365 days';
  END IF;
  DELETE FROM audit_events WHERE occurred_at < now() - older_than;
  GET DIAGNOSTICS removed = ROW_COUNT;
  RETURN removed;
END;
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION purge_audit_events(interval) FROM PUBLIC;

-- +goose Down
DROP FUNCTION purge_audit_events(interval);
DROP TABLE idempotency_keys;
DROP TABLE audit_events;
DROP TABLE application_metrics;
DROP TABLE server_metrics;

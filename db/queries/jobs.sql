-- name: LockJobApplication :one
SELECT server_id, project_id, active_deployment_id, observed_status FROM applications WHERE id = @id AND deleted_at IS NULL FOR UPDATE;

-- name: LockApplicationOfJob :exec
-- Taken before the job is locked, in the order creating a job locks them.
SELECT id FROM applications WHERE id = (SELECT j.application_id FROM jobs j WHERE j.id = @job_id) FOR NO KEY UPDATE;

-- name: InsertJob :exec
INSERT INTO jobs (id, server_id, application_id, deployment_id, type, status, params, not_after, requested_by, created_at)
VALUES (@id, @server_id, @application_id, @deployment_id, @type, 'pending', @params, @not_after, @requested_by, @created_at);

-- name: GetJob :one
SELECT * FROM jobs WHERE id = @id;

-- name: LockJob :one
SELECT * FROM jobs WHERE id = @id FOR UPDATE;

-- name: UpdateJob :exec
UPDATE jobs SET status = @status, offer_count = @offer_count, cancel_requested_at = @cancel_requested_at,
  not_after = @not_after, error_code = @error_code, error_message = @error_message,
  dispatched_at = @dispatched_at, started_at = @started_at, finished_at = @finished_at
WHERE id = @id;

-- name: ListOpenServerJobs :many
SELECT * FROM jobs WHERE server_id = @server_id AND status IN ('pending', 'dispatched', 'running') ORDER BY created_at, id;

-- name: ListOpenApplicationJobs :many
SELECT * FROM jobs WHERE application_id = @application_id AND status IN ('pending', 'dispatched', 'running') ORDER BY created_at, id;

-- name: ListExpiredJobIDs :many
SELECT id FROM jobs WHERE status IN ('pending', 'dispatched', 'running') AND not_after <= @now::timestamptz ORDER BY not_after LIMIT 500;

-- name: GetRoutesGeneration :one
SELECT routes_generation FROM servers WHERE id = @id;

-- name: SetObservedStatus :exec
UPDATE applications SET observed_status = @observed_status, observed_at = @now::timestamptz
WHERE id = @id AND server_id = @server_id AND active_deployment_id = @deployment_id AND deleted_at IS NULL;


-- name: GetDeploymentJob :one
SELECT * FROM jobs WHERE deployment_id = @deployment_id;

-- name: SetActionStatus :exec
-- The outcome of a start, stop or restart, until the next heartbeat.
UPDATE applications SET observed_status = @observed_status, observed_at = @now::timestamptz
WHERE id = @id AND active_deployment_id IS NOT NULL AND observed_status <> 'not_deployed' AND deleted_at IS NULL;

-- name: SetNotDeployed :exec
UPDATE applications SET observed_status = 'not_deployed', observed_at = @now::timestamptz WHERE id = @id;

-- name: GetLastAction :one
SELECT * FROM jobs WHERE application_id = @application_id AND type IN ('start', 'stop', 'restart', 'remove_volume')
ORDER BY created_at DESC, id DESC LIMIT 1;

-- name: ListRemovalsDue :many
-- Removed applications whose server has not confirmed the removal. The
-- parameters of an earlier attempt are repeated.
SELECT a.id, a.server_id, COALESCE(last.params, '{}'::jsonb)::jsonb AS params
FROM applications a
JOIN servers s ON s.id = a.server_id AND s.status = 'online'
LEFT JOIN LATERAL (SELECT j.params, j.finished_at FROM jobs j
  WHERE j.application_id = a.id AND j.type = 'remove_application' ORDER BY j.created_at DESC, j.id DESC LIMIT 1) last ON true
WHERE a.deleted_at <= @before::timestamptz
  AND NOT EXISTS (SELECT 1 FROM jobs j WHERE j.application_id = a.id AND
    (j.status IN ('pending', 'dispatched', 'running') OR (j.type = 'remove_application' AND j.status = 'succeeded')))
  AND (last.finished_at IS NULL OR last.finished_at <= @before::timestamptz)
ORDER BY a.deleted_at
LIMIT 100;

-- name: ListVolumes :many
SELECT sqlc.embed(v), EXISTS (SELECT 1 FROM jobs j WHERE j.application_id = v.application_id AND j.type = 'remove_volume'
  AND j.status IN ('pending', 'dispatched', 'running') AND j.params->>'volume_id' = v.id::text) AS deleting
FROM volumes v WHERE v.application_id = @application_id AND v.deleted_at IS NULL ORDER BY v.name;

-- name: GetVolume :one
SELECT * FROM volumes WHERE id = @id AND deleted_at IS NULL;

-- name: InsertVolume :exec
INSERT INTO volumes (id, application_id, name, mount_path, created_at)
VALUES (@id, @application_id, @name, @mount_path, @created_at);

-- name: SoftDeleteVolume :exec
UPDATE volumes SET deleted_at = @now::timestamptz WHERE id = @id AND application_id = @application_id AND deleted_at IS NULL;

-- name: SoftDeleteApplicationVolumes :exec
UPDATE volumes SET deleted_at = @now::timestamptz WHERE application_id = @application_id AND deleted_at IS NULL;

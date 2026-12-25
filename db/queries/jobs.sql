-- name: LockJobApplication :one
SELECT server_id, project_id FROM applications WHERE id = @id AND deleted_at IS NULL FOR UPDATE;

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

-- name: ListJobVolumes :many
SELECT id, mount_path FROM volumes WHERE application_id = @application_id AND deleted_at IS NULL ORDER BY id;

-- name: GetDeploymentJob :one
SELECT * FROM jobs WHERE deployment_id = @deployment_id;

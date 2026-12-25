-- name: NextDeploymentNumber :one
SELECT (COALESCE(max(number), 0) + 1)::integer FROM deployments WHERE application_id = @application_id;

-- name: InsertDeployment :exec
INSERT INTO deployments (id, application_id, number, type, status, source_deployment_id, git_branch, commit_sha, image_id,
  settings, env_enc, config_version, triggered_by, created_at)
VALUES (@id, @application_id, @number, @type, 'queued', @source_deployment_id, @git_branch, @commit_sha, @image_id,
  @settings, @env_enc, @config_version, @triggered_by, @created_at);

-- name: GetDeployment :one
SELECT sqlc.embed(d), u.display_name, a.project_id, a.server_id, s.status AS server_status
FROM deployments d
JOIN applications a ON a.id = d.application_id
JOIN servers s ON s.id = a.server_id
JOIN users u ON u.id = d.triggered_by
WHERE d.id = @id AND a.deleted_at IS NULL;

-- name: ListDeployments :many
SELECT sqlc.embed(d), u.display_name, a.project_id, a.server_id, s.status AS server_status
FROM deployments d
JOIN applications a ON a.id = d.application_id
JOIN servers s ON s.id = a.server_id
JOIN users u ON u.id = d.triggered_by
WHERE d.application_id = @application_id AND a.deleted_at IS NULL
  AND (sqlc.narg('before_id')::uuid IS NULL OR d.id < sqlc.narg('before_id')::uuid)
ORDER BY d.id DESC
LIMIT @max_rows;

-- name: GetDeploymentRow :one
SELECT * FROM deployments WHERE id = @id;

-- name: UpdateDeployment :exec
UPDATE deployments SET status = @status, settings = @settings, commit_sha = @commit_sha, image_id = @image_id, image_retained = @image_retained,
  error_code = @error_code, error_message = @error_message, started_at = @started_at, finished_at = @finished_at
WHERE id = @id;

-- name: ActivateDeployment :exec
UPDATE applications SET active_deployment_id = @deployment_id, observed_status = 'running', observed_at = @now::timestamptz
WHERE applications.id = @application_id AND (active_deployment_id IS NULL OR active_deployment_id IN
  (SELECT o.id FROM deployments o WHERE o.application_id = @application_id AND o.number <= @number));

-- name: ReleaseOldImages :exec
-- The agent keeps the active image and the 5 most recent successful images.
UPDATE deployments SET image_retained = false
WHERE deployments.application_id = @application_id AND image_retained
  AND deployments.image_id NOT IN (SELECT k.image_id FROM deployments k WHERE k.application_id = @application_id
    AND k.status = 'succeeded' AND k.image_id IS NOT NULL GROUP BY k.image_id ORDER BY max(k.number) DESC LIMIT 5)
  AND deployments.image_id IS DISTINCT FROM (SELECT act.image_id FROM applications ap
    JOIN deployments act ON act.id = ap.active_deployment_id WHERE ap.id = @application_id);

-- name: ReleaseImage :exec
UPDATE deployments SET image_retained = false
WHERE application_id = @application_id AND image_id = @image_id;

-- name: GetProjectMemberRole :one
SELECT role FROM project_members WHERE project_id = @project_id AND user_id = @user_id;

-- name: GetApplicationRuntime :one
SELECT a.project_id, a.server_id, a.active_deployment_id, a.observed_status, s.status AS server_status
FROM applications a JOIN servers s ON s.id = a.server_id
WHERE a.id = @id AND a.deleted_at IS NULL;

-- name: GetIdempotencyKey :one
SELECT request_hash, response_body FROM idempotency_keys WHERE user_id = @user_id AND key = @key AND created_at > @since;

-- name: InsertIdempotencyKey :execrows
INSERT INTO idempotency_keys (user_id, key, request_hash, response_status, response_body, created_at)
VALUES (@user_id, @key, @request_hash, 202, @response_body, @created_at)
ON CONFLICT (user_id, key) DO UPDATE SET request_hash = EXCLUDED.request_hash,
  response_body = EXCLUDED.response_body, created_at = EXCLUDED.created_at
WHERE idempotency_keys.created_at <= @since;

-- name: PurgeIdempotencyKeys :exec
DELETE FROM idempotency_keys WHERE created_at <= @before;

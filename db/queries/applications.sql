-- name: ListApplications :many
SELECT sqlc.embed(a), s.status AS server_status, d.config_version AS active_config_version,
  EXISTS (SELECT 1 FROM volumes v WHERE v.application_id = a.id AND v.deleted_at IS NULL) AS has_volumes
FROM applications a
JOIN servers s ON s.id = a.server_id
LEFT JOIN deployments d ON d.id = a.active_deployment_id
WHERE a.project_id = @project_id AND a.deleted_at IS NULL
  AND (sqlc.narg('before_id')::uuid IS NULL OR a.id < sqlc.narg('before_id')::uuid)
ORDER BY a.id DESC
LIMIT @max_rows;

-- name: GetApplication :one
SELECT sqlc.embed(a), s.status AS server_status, d.config_version AS active_config_version,
  EXISTS (SELECT 1 FROM volumes v WHERE v.application_id = a.id AND v.deleted_at IS NULL) AS has_volumes
FROM applications a
JOIN servers s ON s.id = a.server_id
JOIN projects p ON p.id = a.project_id
LEFT JOIN deployments d ON d.id = a.active_deployment_id
WHERE a.id = @id AND a.deleted_at IS NULL AND p.deleted_at IS NULL;

-- name: LockApplication :one
SELECT * FROM applications WHERE id = @id AND deleted_at IS NULL FOR UPDATE;

-- name: LockGrantForApplication :one
SELECT project_id FROM project_servers
WHERE project_id = @project_id AND server_id = @server_id AND revoked_at IS NULL
FOR SHARE;

-- name: GetGitCredentialHost :one
SELECT host FROM git_credentials WHERE id = @id AND project_id = @project_id FOR SHARE;

-- name: InsertApplication :exec
INSERT INTO applications (id, project_id, server_id, name, slug, git_url, git_branch, git_credential_id,
  context_dir, dockerfile_path, container_port, health_path, health_timeout_seconds, memory_mb, cpu_millis,
  created_at, updated_at)
VALUES (@id, @project_id, @server_id, @name, @slug, @git_url, @git_branch, @git_credential_id,
  @context_dir, @dockerfile_path, @container_port, @health_path, @health_timeout_seconds, @memory_mb, @cpu_millis,
  @created_at, @created_at);

-- name: UpdateApplication :exec
UPDATE applications SET name = @name, git_url = @git_url, git_branch = @git_branch,
  git_credential_id = @git_credential_id, context_dir = @context_dir, dockerfile_path = @dockerfile_path,
  container_port = @container_port, health_path = @health_path,
  health_timeout_seconds = @health_timeout_seconds, memory_mb = @memory_mb, cpu_millis = @cpu_millis,
  config_version = @config_version, updated_at = @now::timestamptz
WHERE id = @id;

-- name: SoftDeleteApplication :exec
UPDATE applications SET deleted_at = @now::timestamptz, updated_at = @now::timestamptz, git_credential_id = NULL
WHERE id = @id;

-- name: ListApplicationVolumeIDs :many
SELECT id FROM volumes WHERE application_id = @application_id AND deleted_at IS NULL ORDER BY id;

-- name: DeleteApplicationDomains :execrows
DELETE FROM domains WHERE application_id = @application_id;

-- name: ListEnvVars :many
SELECT key, value_enc, is_secret, available_at_build FROM application_env_vars
WHERE application_id = @application_id ORDER BY key COLLATE "C";

-- name: UpsertEnvVar :exec
INSERT INTO application_env_vars (application_id, key, value_enc, is_secret, available_at_build, updated_by, updated_at)
VALUES (@application_id, @key, @value_enc, @is_secret, @available_at_build, @updated_by, @updated_at)
ON CONFLICT (application_id, key) DO UPDATE SET value_enc = EXCLUDED.value_enc, is_secret = EXCLUDED.is_secret,
  available_at_build = EXCLUDED.available_at_build, updated_by = EXCLUDED.updated_by, updated_at = EXCLUDED.updated_at;

-- name: DeleteEnvVar :execrows
DELETE FROM application_env_vars WHERE application_id = @application_id AND key = @key;

-- name: BumpConfigVersion :exec
UPDATE applications SET config_version = config_version + 1, updated_at = @now::timestamptz WHERE id = @id;

-- name: GetGitCredentialSecret :one
SELECT host, username, token_enc FROM git_credentials WHERE id = @id AND project_id = @project_id;

-- name: CountActiveDeployJobs :one
SELECT count(*) FROM jobs
WHERE application_id = @application_id::uuid AND type = 'deploy' AND status IN ('pending', 'dispatched', 'running');

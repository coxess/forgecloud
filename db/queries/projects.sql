-- name: ListProjects :many
-- Members see their own projects. With all_projects, administrators see every
-- project.
SELECT p.id, p.name, p.slug, p.created_at, COALESCE(pm.role, '')::text AS role
FROM projects p
LEFT JOIN project_members pm ON pm.project_id = p.id AND pm.user_id = @user_id
WHERE p.deleted_at IS NULL
  AND (@all_projects::boolean OR pm.user_id IS NOT NULL)
  AND (sqlc.narg('before_id')::uuid IS NULL OR p.id < sqlc.narg('before_id')::uuid)
ORDER BY p.id DESC
LIMIT @max_rows;

-- name: GetProject :one
SELECT p.id, p.name, p.slug, p.created_at, COALESCE(pm.role, '')::text AS role
FROM projects p
LEFT JOIN project_members pm ON pm.project_id = p.id AND pm.user_id = @user_id
WHERE p.id = @id AND p.deleted_at IS NULL;

-- name: InsertProject :exec
INSERT INTO projects (id, name, slug, created_by, created_at, updated_at)
VALUES (@id, @name, @slug, @created_by, @created_at, @created_at);

-- name: InsertProjectOwner :exec
INSERT INTO project_members (project_id, user_id, role) VALUES (@project_id, @user_id, 'owner');

-- name: ListProjectServers :many
SELECT s.id, s.name, s.status, s.public_ipv4, s.public_ipv6
FROM project_servers ps
JOIN servers s ON s.id = ps.server_id
WHERE ps.project_id = @project_id AND ps.revoked_at IS NULL AND s.deleted_at IS NULL
ORDER BY s.name, s.id;

-- name: LockLiveServer :one
SELECT id FROM servers WHERE id = @id AND deleted_at IS NULL FOR SHARE;

-- name: UpsertProjectServer :exec
INSERT INTO project_servers (project_id, server_id, granted_by)
VALUES (@project_id, @server_id, @granted_by)
ON CONFLICT (project_id, server_id) DO UPDATE
SET revoked_at = NULL, granted_by = EXCLUDED.granted_by
WHERE project_servers.revoked_at IS NOT NULL;

-- name: LockProjectServer :one
SELECT project_id FROM project_servers
WHERE project_id = @project_id AND server_id = @server_id AND revoked_at IS NULL
FOR UPDATE;

-- name: CountProjectApplicationsOnServer :one
SELECT count(*) FROM applications
WHERE project_id = @project_id AND server_id = @server_id AND deleted_at IS NULL;

-- name: RevokeProjectServer :exec
UPDATE project_servers SET revoked_at = @now::timestamptz
WHERE project_id = @project_id AND server_id = @server_id;

-- name: ListGitCredentials :many
SELECT id, project_id, name, host, username, created_at FROM git_credentials
WHERE project_id = @project_id ORDER BY name;

-- name: InsertGitCredential :exec
INSERT INTO git_credentials (id, project_id, name, host, username, token_enc, created_by, created_at)
VALUES (@id, @project_id, @name, @host, @username, @token_enc, @created_by, @created_at);

-- name: LockGitCredential :one
SELECT id FROM git_credentials WHERE id = @id AND project_id = @project_id FOR UPDATE;

-- name: CountGitCredentialUses :one
SELECT count(*) FROM applications WHERE git_credential_id = @id::uuid AND deleted_at IS NULL;

-- name: DeleteGitCredential :exec
DELETE FROM git_credentials WHERE id = @id AND project_id = @project_id;

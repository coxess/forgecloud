-- Queries owned by the servers module. See docs/04-api/server-management.md.

-- name: InsertServer :one
INSERT INTO servers (id, name, public_ipv4, public_ipv6, created_by)
VALUES (@id, @name, @public_ipv4, @public_ipv6, @created_by)
RETURNING *;

-- name: GetServer :one
SELECT * FROM servers WHERE id = @id AND deleted_at IS NULL;

-- name: GetServerForUpdate :one
SELECT * FROM servers WHERE id = @id AND deleted_at IS NULL FOR UPDATE;

-- name: ListServers :many
SELECT * FROM servers
WHERE deleted_at IS NULL
  AND (sqlc.narg('before_id')::uuid IS NULL OR id < sqlc.narg('before_id')::uuid)
ORDER BY id DESC
LIMIT @max_rows;

-- name: ListServersForMember :many
-- Members see only servers granted to a project they belong to.
SELECT s.* FROM servers s
WHERE s.deleted_at IS NULL
  AND (sqlc.narg('before_id')::uuid IS NULL OR s.id < sqlc.narg('before_id')::uuid)
  AND EXISTS (
    SELECT 1 FROM project_servers ps
    JOIN project_members pm ON pm.project_id = ps.project_id
    JOIN projects p ON p.id = ps.project_id
    WHERE ps.server_id = s.id AND ps.revoked_at IS NULL
      AND pm.user_id = @user_id AND p.deleted_at IS NULL)
ORDER BY s.id DESC
LIMIT @max_rows;

-- name: ServerGrantedToUser :one
SELECT EXISTS (
  SELECT 1 FROM project_servers ps
  JOIN project_members pm ON pm.project_id = ps.project_id
  JOIN projects p ON p.id = ps.project_id
  WHERE ps.server_id = @server_id AND ps.revoked_at IS NULL
    AND pm.user_id = @user_id AND p.deleted_at IS NULL);

-- name: CountServersByStatus :many
SELECT status, count(*) AS total FROM servers WHERE deleted_at IS NULL GROUP BY status;

-- name: CountServersByStatusForMember :many
SELECT s.status, count(*) AS total FROM servers s
WHERE s.deleted_at IS NULL
  AND EXISTS (
    SELECT 1 FROM project_servers ps
    JOIN project_members pm ON pm.project_id = ps.project_id
    JOIN projects p ON p.id = ps.project_id
    WHERE ps.server_id = s.id AND ps.revoked_at IS NULL
      AND pm.user_id = @user_id AND p.deleted_at IS NULL)
GROUP BY s.status;

-- name: UpdateServer :one
UPDATE servers SET name = @name, public_ipv4 = @public_ipv4, public_ipv6 = @public_ipv6
WHERE id = @id AND deleted_at IS NULL
RETURNING *;

-- name: CountApplicationsOnServer :one
-- Includes soft-deleted applications whose removal the agent has not confirmed.
SELECT count(*) FROM applications a
WHERE a.server_id = @server_id
  AND (a.deleted_at IS NULL OR NOT EXISTS (
    SELECT 1 FROM jobs j
    WHERE j.application_id = a.id AND j.type = 'remove_application' AND j.status = 'succeeded'));

-- name: SoftDeleteServer :execrows
UPDATE servers SET deleted_at = @now::timestamptz, status = 'revoked' WHERE id = @id AND deleted_at IS NULL;

-- name: RevokeServerGrants :exec
UPDATE project_servers SET revoked_at = @now::timestamptz WHERE server_id = @server_id AND revoked_at IS NULL;

-- name: SetServerRevoked :one
UPDATE servers SET status = 'revoked' WHERE id = @id AND deleted_at IS NULL
RETURNING *;

-- name: InsertEnrollmentToken :exec
INSERT INTO server_enrollment_tokens (id, server_id, token_hash, expires_at, created_by)
VALUES (@id, @server_id, @token_hash, @expires_at, @created_by);

-- name: DeleteUnusedEnrollmentTokens :exec
DELETE FROM server_enrollment_tokens WHERE server_id = @server_id AND used_at IS NULL;

-- name: FindEnrollmentToken :one
SELECT t.server_id FROM server_enrollment_tokens t
JOIN servers s ON s.id = t.server_id
WHERE t.token_hash = @token_hash AND t.used_at IS NULL AND t.expires_at > @now::timestamptz
  AND s.deleted_at IS NULL;

-- name: ConsumeEnrollmentToken :one
-- Atomic: of concurrent attempts with one token, exactly one updates the row.
UPDATE server_enrollment_tokens SET used_at = @now::timestamptz
WHERE token_hash = @token_hash AND used_at IS NULL AND expires_at > @now::timestamptz
RETURNING server_id;

-- name: EnrollServer :execrows
UPDATE servers SET status = 'pending', agent_version = @agent_version, host_info = @host_info
WHERE id = @id AND deleted_at IS NULL;

-- name: RevokeServerCertificates :exec
UPDATE agent_certificates SET revoked_at = @now::timestamptz WHERE server_id = @server_id AND revoked_at IS NULL;

-- name: InsertAgentCertificate :exec
INSERT INTO agent_certificates (serial, server_id, public_key_sha256, not_after)
VALUES (@serial, @server_id, @public_key_sha256, @not_after);

-- name: GetAgentCertificate :one
SELECT c.server_id, c.revoked_at, s.status AS server_status, s.deleted_at AS server_deleted_at
FROM agent_certificates c
JOIN servers s ON s.id = c.server_id
WHERE c.serial = @serial;

-- name: MarkServerConnected :execrows
UPDATE servers
SET status = 'online', agent_version = @agent_version, host_info = @host_info,
    last_seen_at = @now::timestamptz, routes_applied_generation = @applied_generation
WHERE id = @id AND status <> 'revoked' AND deleted_at IS NULL;

-- name: RecordServerHeartbeat :execrows
UPDATE servers SET status = 'online', last_seen_at = @now::timestamptz
WHERE id = @id AND status <> 'revoked' AND deleted_at IS NULL;

-- name: SetRoutesApplied :exec
UPDATE servers SET routes_applied_generation = @generation, routes_error = @routes_error WHERE id = @id;

-- name: MarkSilentServersOffline :many
UPDATE servers SET status = 'offline'
WHERE status = 'online' AND deleted_at IS NULL
  AND (last_seen_at IS NULL OR last_seen_at < @cutoff::timestamptz)
RETURNING id;

-- name: ListExpiringServers :many
-- Servers whose newest usable certificate expires before the given time.
SELECT c.server_id, max(c.not_after)::timestamptz AS not_after
FROM agent_certificates c
JOIN servers s ON s.id = c.server_id
WHERE c.revoked_at IS NULL AND s.deleted_at IS NULL AND s.status <> 'revoked'
GROUP BY c.server_id
HAVING max(c.not_after) < @expires_before::timestamptz;

-- name: HasLiveAgentCertificates :one
SELECT EXISTS (SELECT 1 FROM agent_certificates WHERE revoked_at IS NULL AND not_after > @now::timestamptz);

-- name: DeleteExpiredEnrollmentTokens :execrows
DELETE FROM server_enrollment_tokens WHERE expires_at < @expired_before;

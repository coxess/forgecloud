-- name: ListDomains :many
SELECT sqlc.embed(d), a.project_id, a.server_id, s.public_ipv4, s.public_ipv6
FROM domains d
JOIN applications a ON a.id = d.application_id
JOIN servers s ON s.id = a.server_id
WHERE d.application_id = @application_id AND a.deleted_at IS NULL
ORDER BY d.hostname;

-- name: GetDomain :one
SELECT sqlc.embed(d), a.project_id, a.server_id, s.public_ipv4, s.public_ipv6
FROM domains d
JOIN applications a ON a.id = d.application_id
JOIN servers s ON s.id = a.server_id
WHERE d.id = @id AND a.deleted_at IS NULL;

-- name: ListPendingDomains :many
SELECT sqlc.embed(d), a.project_id, a.server_id, s.public_ipv4, s.public_ipv6
FROM domains d
JOIN applications a ON a.id = d.application_id
JOIN servers s ON s.id = a.server_id
WHERE d.status = 'pending_dns' AND a.deleted_at IS NULL
ORDER BY d.checked_at NULLS FIRST
LIMIT @max_rows;

-- name: ListServerDomains :many
SELECT sqlc.embed(d), a.project_id, a.server_id, s.public_ipv4, s.public_ipv6
FROM domains d
JOIN applications a ON a.id = d.application_id
JOIN servers s ON s.id = a.server_id
WHERE a.server_id = @server_id AND a.deleted_at IS NULL
ORDER BY d.hostname;

-- name: LockDomainApplication :one
SELECT server_id FROM applications WHERE id = @id AND deleted_at IS NULL FOR SHARE;

-- name: InsertDomain :exec
INSERT INTO domains (id, application_id, hostname, created_at) VALUES (@id, @application_id, @hostname, @created_at);

-- name: LockDomain :one
SELECT * FROM domains WHERE id = @id FOR UPDATE;

-- name: UpdateDomain :exec
UPDATE domains SET status = @status, last_error = @last_error, checked_at = @checked_at WHERE id = @id;

-- name: DeleteDomain :exec
DELETE FROM domains WHERE id = @id;

-- name: BumpRoutesGeneration :exec
UPDATE servers SET routes_generation = routes_generation + 1 WHERE id = @id;

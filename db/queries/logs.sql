-- name: LockDeploymentLog :one
SELECT log_bytes, log_truncated FROM deployments WHERE id = @id FOR UPDATE;

-- name: InsertDeploymentLog :execrows
INSERT INTO deployment_logs (deployment_id, seq, stream, phase, logged_at, content)
VALUES (@deployment_id, @seq, @stream, @phase, @logged_at, @content)
ON CONFLICT (deployment_id, seq) DO NOTHING;

-- name: HasDeploymentLog :one
SELECT EXISTS (SELECT 1 FROM deployment_logs WHERE deployment_id = @deployment_id AND seq = @seq);

-- name: SetDeploymentLogSize :exec
UPDATE deployments SET log_bytes = @log_bytes, log_truncated = @log_truncated WHERE id = @id;

-- name: ListDeploymentLogs :many
SELECT * FROM deployment_logs WHERE deployment_id = @deployment_id AND seq > @after_seq ORDER BY seq LIMIT @max_rows;

-- Queries owned by the audit module. The table is append-only.

-- name: InsertAuditEvent :exec
INSERT INTO audit_events (id, occurred_at, actor_type, actor_id, action, target_type, target_id, project_id, outcome, ip, request_id, details)
VALUES (@id, @occurred_at, @actor_type, @actor_id, @action, @target_type, @target_id, @project_id, @outcome, @ip, @request_id, @details);

-- name: PurgeAuditEvents :one
-- The function refuses to delete anything younger than 365 days.
SELECT purge_audit_events(@older_than::interval)::bigint;

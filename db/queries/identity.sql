-- Queries owned by the identity module. See docs/04-api/authentication.md.

-- name: CountUsers :one
SELECT count(*) FROM users;

-- name: GetUserByEmail :one
SELECT * FROM users WHERE lower(email) = lower(@email::text);

-- name: UpdatePasswordHash :exec
-- Used to raise hashing parameters at the next successful login.
UPDATE users SET password_hash = @password_hash, updated_at = now() WHERE id = @id;

-- name: InsertUser :one
INSERT INTO users (id, email, display_name, password_hash, instance_role)
VALUES (@id, @email, @display_name, @password_hash, @instance_role)
RETURNING *;

-- name: LockBootstrap :exec
-- Serialises bootstrap attempts, so that two tokens cannot create two first
-- administrators. The lock is released with the transaction.
SELECT pg_advisory_xact_lock(hashtext('forgecloud.bootstrap')::bigint);

-- name: InsertUserToken :exec
INSERT INTO user_tokens (id, purpose, token_hash, email, user_id, instance_role, created_by, expires_at)
VALUES (@id, @purpose, @token_hash, @email, @user_id, @instance_role, @created_by, @expires_at);

-- name: DeleteUnusedUserTokens :exec
DELETE FROM user_tokens WHERE purpose = @purpose AND used_at IS NULL;

-- name: ConsumeUserToken :one
UPDATE user_tokens SET used_at = @now::timestamptz
WHERE token_hash = @token_hash AND purpose = @purpose AND used_at IS NULL AND expires_at > @now::timestamptz
RETURNING id;

-- name: InsertSession :exec
INSERT INTO sessions (id, user_id, token_hash, ip, user_agent, created_at, last_seen_at, expires_at)
VALUES (@id, @user_id, @token_hash, @ip, @user_agent, @created_at, @last_seen_at, @expires_at);

-- name: GetSessionByTokenHash :one
SELECT sessions.id AS session_id, sessions.user_id, sessions.created_at, sessions.last_seen_at,
       sessions.expires_at, users.email, users.display_name, users.instance_role, users.disabled_at
FROM sessions
JOIN users ON users.id = sessions.user_id
WHERE sessions.token_hash = @token_hash;

-- name: TouchSession :exec
UPDATE sessions SET last_seen_at = @now WHERE id = @id AND last_seen_at < @now;

-- name: DeleteSession :execrows
DELETE FROM sessions WHERE id = @id;

-- name: DeleteSessionByTokenHash :execrows
DELETE FROM sessions WHERE token_hash = @token_hash;

-- name: DeleteExpiredSessions :execrows
DELETE FROM sessions WHERE expires_at < @expired_before OR last_seen_at < @idle_before;

-- name: DeleteExpiredUserTokens :execrows
DELETE FROM user_tokens WHERE expires_at < @expired_before;

-- name: DeleteExpiredIdempotencyKeys :execrows
DELETE FROM idempotency_keys WHERE created_at < @created_before;

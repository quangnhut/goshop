-- name: CreateUser :one
INSERT INTO users (id, email, password_hash, name, role)
VALUES ($1, $2, $3, $4, $5)
RETURNING *;

-- name: EnsureAdmin :exec
INSERT INTO users (id, email, password_hash, name, role)
VALUES ($1, $2, $3, 'Administrator', 'admin')
ON CONFLICT (email) DO NOTHING;

-- name: GetUserByEmail :one
SELECT * FROM users WHERE email = $1;

-- name: GetUser :one
SELECT * FROM users WHERE id = $1;

-- name: UpdateUserName :one
UPDATE users SET name = $2 WHERE id = $1 RETURNING *;

-- name: CreateRefreshToken :exec
INSERT INTO refresh_tokens (token_hash, user_id, family_id, expires_at)
VALUES ($1, $2, $3, $4);

-- name: GetRefreshTokenForUpdate :one
SELECT * FROM refresh_tokens WHERE token_hash = $1 FOR UPDATE;

-- name: MarkRefreshTokenUsed :exec
UPDATE refresh_tokens SET used_at = now() WHERE token_hash = $1;

-- name: DeleteTokenFamily :exec
DELETE FROM refresh_tokens WHERE family_id = $1;

-- name: DeleteTokenFamilyByHash :exec
DELETE FROM refresh_tokens
WHERE family_id = (SELECT t.family_id FROM refresh_tokens t WHERE t.token_hash = $1);

-- name: DeleteExpiredTokens :execrows
DELETE FROM refresh_tokens WHERE expires_at < now();

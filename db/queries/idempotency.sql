-- name: InsertIdempotencyKey :execrows
INSERT INTO idempotency_keys (actor, key, request_hash) VALUES (?, ?, ?) ON CONFLICT DO NOTHING;

-- name: GetIdempotencyKey :one
SELECT * FROM idempotency_keys WHERE actor = ? AND key = ?;

-- name: CompleteIdempotencyKey :execrows
UPDATE idempotency_keys SET status = ?, response = ? WHERE actor = ? AND key = ? AND status IS NULL;

-- name: ReleaseIdempotencyKey :exec
DELETE FROM idempotency_keys WHERE actor = ? AND key = ? AND status IS NULL;

-- name: PurgeIdempotencyKeys :exec
DELETE FROM idempotency_keys WHERE created_at < ?;

-- name: ListNotifications :many
SELECT * FROM notifications
WHERE deleted_at IS NULL
  AND (sqlc.narg(before) IS NULL OR id < sqlc.narg(before))
  AND (sqlc.narg(unread) IS NULL OR read_at IS NULL)
ORDER BY id DESC
LIMIT sqlc.arg(lim);

-- name: GetNotification :one
SELECT * FROM notifications WHERE id = ?;

-- name: CreateNotification :one
INSERT INTO notifications (id, body, ref) VALUES (?, ?, ?) RETURNING *;

-- name: SaveNotification :one
UPDATE notifications SET read_at = ?,
  version = version + 1, updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
WHERE id = ? RETURNING *;

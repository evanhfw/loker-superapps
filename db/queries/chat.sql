-- Queries of the chat, action and task commands in internal/service.

-- name: GetThread :one
SELECT * FROM threads WHERE id = ? AND deleted_at IS NULL;

-- name: GetThreadByRef :one
SELECT * FROM threads WHERE ref = ? AND deleted_at IS NULL;

-- name: ChatListThreads :many
SELECT * FROM threads WHERE deleted_at IS NULL ORDER BY id DESC;

-- name: CreateThread :one
INSERT INTO threads (id, ref) VALUES (?, ?) RETURNING *;

-- name: SetThreadSession :one
UPDATE threads SET hermes_session_id = ?,
  version = version + 1, updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
WHERE id = ? RETURNING *;

-- name: GetMessage :one
SELECT * FROM messages WHERE id = ? AND deleted_at IS NULL;

-- name: ChatListMessages :many
SELECT * FROM messages WHERE thread_id = ? AND deleted_at IS NULL ORDER BY id;

-- name: CreateMessage :one
INSERT INTO messages (id, thread_id, role, content, status) VALUES (?, ?, ?, ?, ?) RETURNING *;

-- name: SaveMessage :one
UPDATE messages SET content = ?, status = ?, tool_steps = ?, error = ?, prompt_tokens = ?, completion_tokens = ?, total_tokens = ?,
  version = version + 1, updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
WHERE id = ? RETURNING *;

-- name: CountAnsweredChats :one
SELECT COUNT(*) FROM tasks t JOIN messages m ON m.id = json_extract(t.payload, '$.message_id')
WHERE t.ref = ? AND t.kind = 'chat' AND m.status IN ('ok', 'partial');

-- name: SumTokensSince :one
SELECT CAST(COALESCE(SUM(total_tokens), 0) AS INTEGER) FROM messages WHERE created_at >= ?;

-- name: CreateTask :exec
INSERT INTO tasks (id, kind, ref, payload) VALUES (?, ?, ?, ?);

-- name: GetTask :one
SELECT * FROM tasks WHERE id = ?;

-- name: GetTaskByMessage :one
SELECT * FROM tasks WHERE json_extract(payload, '$.message_id') = CAST(sqlc.arg(message_id) AS TEXT) ORDER BY id DESC LIMIT 1;

-- name: NextTask :one
-- One run per thread at a time: both would write the same Hermes session.
SELECT * FROM tasks AS t
WHERE t.status = 'queued' AND t.deleted_at IS NULL AND t.kind IN ('chat', 'action')
  AND NOT EXISTS (SELECT 1 FROM tasks r WHERE r.status = 'running' AND r.ref = t.ref)
ORDER BY t.id LIMIT 1;

-- name: ListRunningTasks :many
SELECT * FROM tasks WHERE status = 'running' AND deleted_at IS NULL AND kind IN ('chat', 'action') ORDER BY id;

-- name: SaveTask :exec
UPDATE tasks SET status = ?, attempts = ?, error = ?,
  version = version + 1, updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
WHERE id = ?;

-- name: GetAction :one
SELECT * FROM actions WHERE (id = CAST(sqlc.arg(id) AS TEXT) OR legacy_id = CAST(sqlc.arg(id) AS TEXT)) AND deleted_at IS NULL;

-- name: ChatListActions :many
SELECT * FROM actions WHERE deleted_at IS NULL AND (sqlc.narg(status) IS NULL OR status = sqlc.narg(status)) ORDER BY created_at DESC, id DESC;

-- name: FindLiveAction :one
SELECT * FROM actions
WHERE deleted_at IS NULL AND kind = sqlc.arg(kind) AND status IN ('queued', 'running', 'proposed')
  AND json_extract(payload, '$.url') = CAST(sqlc.arg(url) AS TEXT)
ORDER BY id DESC LIMIT 1;

-- name: LatestProposedAction :one
SELECT * FROM actions WHERE deleted_at IS NULL AND status = 'proposed' ORDER BY updated_at DESC, id DESC LIMIT 1;

-- name: CreateAction :one
-- version 2: owned by the app.
INSERT INTO actions (id, kind, ref, payload, status, requested_by, version) VALUES (?, ?, ?, ?, ?, ?, 2) RETURNING *;

-- name: SaveAction :one
UPDATE actions SET status = ?, payload = ?, decided_by = ?, decided_at = ?,
  version = version + 1, updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
WHERE id = ? RETURNING *;

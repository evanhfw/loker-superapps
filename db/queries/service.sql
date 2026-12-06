-- Queries of internal/service. Every update bumps version, which also keeps the importer off the row.

-- name: AppendEvent :one
INSERT INTO events (id, actor, type, ref, payload) VALUES (?, ?, ?, ?, ?) RETURNING *;

-- name: SetJobTriage :one
UPDATE jobs SET triage = ?, triage_reason = ?,
  version = version + 1, updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
WHERE id = ? RETURNING *;

-- name: GetWatchItem :one
SELECT * FROM watch_items WHERE id = ?;

-- name: FindWatchItemForJob :one
SELECT * FROM watch_items WHERE deleted_at IS NULL AND (job_id = sqlc.arg(job_id) OR url = sqlc.arg(url)) ORDER BY id LIMIT 1;

-- name: CreateWatchItem :one
-- legacy_id = id and version 2: a re-import of the mirrored JSON finds the item and leaves it alone.
INSERT INTO watch_items (id, legacy_id, job_id, company, role, url, type, location, salary_text, deadline, deadline_note,
  gates, how_to_apply, flow, why_fit, gap, version)
VALUES (sqlc.arg(id), sqlc.arg(id), sqlc.arg(job_id), sqlc.arg(company), sqlc.arg(role), sqlc.arg(url), sqlc.arg(type),
  sqlc.arg(location), sqlc.arg(salary_text), sqlc.arg(deadline), sqlc.arg(deadline_note), sqlc.arg(gates),
  sqlc.arg(how_to_apply), sqlc.arg(flow), sqlc.arg(why_fit), sqlc.arg(gap), 2)
RETURNING *;

-- name: SaveWatchItem :one
UPDATE watch_items SET status = ?, status_note = ?, snooze_until = ?, deleted_at = ?,
  version = version + 1, updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
WHERE id = ? RETURNING *;

-- name: GetApplication :one
SELECT * FROM applications WHERE id = ?;

-- name: FindApplicationForWatch :one
SELECT * FROM applications WHERE watch_id = ? AND deleted_at IS NULL ORDER BY id LIMIT 1;

-- name: CreateApplication :one
-- version 2: owned by the app, so the importer leaves it alone.
INSERT INTO applications (id, legacy_key, company, role, url, watch_id, job_id, version)
VALUES (?, ?, ?, ?, ?, ?, ?, 2)
RETURNING *;

-- name: SaveApplication :one
UPDATE applications SET legacy_key = ?, current_step_id = ?, archived_at = ?, lesson = ?, deleted_at = ?,
  version = version + 1, updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
WHERE id = ? RETURNING *;

-- name: GetStep :one
SELECT * FROM steps WHERE id = ?;

-- name: CreateStep :one
INSERT INTO steps (id, application_id, ord, label, phase) VALUES (?, ?, ?, ?, ?) RETURNING *;

-- name: SaveStep :one
UPDATE steps SET ord = ?, done_at = ?, deleted_at = ?,
  version = version + 1, updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
WHERE id = ? RETURNING *;

-- name: GetNote :one
SELECT * FROM notes WHERE id = ?;

-- name: CreateNote :one
INSERT INTO notes (id, application_id, author, body) VALUES (?, ?, ?, ?) RETURNING *;

-- name: SaveNote :one
UPDATE notes SET body = ?, deleted_at = ?,
  version = version + 1, updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
WHERE id = ? RETURNING *;

-- name: GetDocument :one
SELECT * FROM documents WHERE id = ?;

-- name: CreateDocument :one
INSERT INTO documents (id, application_id, kind, source_path, resume_id, status) VALUES (?, ?, ?, ?, ?, ?) RETURNING *;

-- name: SaveDocument :one
UPDATE documents SET kind = ?, source_path = ?, resume_id = ?, status = ?, deleted_at = ?,
  version = version + 1, updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
WHERE id = ? RETURNING *;

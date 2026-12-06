-- name: UpsertSession :exec
INSERT INTO sessions (id, created_at, kind, stats, source_counts, filtered, digest_md, backfill_source, session_mtime, verdicts_mtime)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (id) DO UPDATE SET
  created_at = excluded.created_at,
  kind = excluded.kind,
  stats = excluded.stats,
  source_counts = excluded.source_counts,
  filtered = excluded.filtered,
  digest_md = COALESCE(excluded.digest_md, sessions.digest_md),
  backfill_source = excluded.backfill_source,
  session_mtime = excluded.session_mtime,
  verdicts_mtime = COALESCE(excluded.verdicts_mtime, sessions.verdicts_mtime);

-- name: ListSessionMtimes :many
SELECT id, session_mtime, verdicts_mtime FROM sessions;

-- name: GetJobByURL :one
SELECT * FROM jobs WHERE url = ?;

-- name: GetJob :one
SELECT * FROM jobs WHERE id = ?;

-- name: InsertJob :exec
INSERT INTO jobs (id, url, title) VALUES (?, ?, ?);

-- name: UpdateJob :exec
UPDATE jobs SET source = ?, external_id = ?, title = ?, company = ?, location = ?, salary_text = ?, work_type = ?,
  extra = ?, score = ?, session_id = ?, verdict = ?, verdict_reason = ?, verdict_rank = ?, verdict_session_id = ?,
  version = version + 1, updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
WHERE id = ?;

-- name: AddSighting :exec
INSERT INTO job_sightings (job_id, session_id) VALUES (?, ?) ON CONFLICT DO NOTHING;

-- name: SetSightingVerdict :exec
UPDATE job_sightings SET verdict = ?, verdict_reason = ?, verdict_rank = ? WHERE job_id = ? AND session_id = ?;

-- name: ClearSessionVerdicts :exec
UPDATE job_sightings SET verdict = NULL, verdict_reason = NULL, verdict_rank = NULL WHERE session_id = ?;

-- name: ListSessionJobIDs :many
SELECT job_id FROM job_sightings WHERE session_id = ?;

-- name: ListJobSightings :many
SELECT * FROM job_sightings WHERE job_id = ? ORDER BY session_id;

-- name: GetWatchItemByLegacyID :one
SELECT * FROM watch_items WHERE legacy_id = ?;

-- name: InsertWatchItem :exec
INSERT INTO watch_items (id, legacy_id, company, role) VALUES (?, ?, ?, ?);

-- name: UpdateWatchItem :exec
UPDATE watch_items SET company = ?, role = ?, url = ?, type = ?, location = ?, salary_text = ?, deadline = ?, gates = ?,
  how_to_apply = ?, flow = ?, why_fit = ?, gap = ?, status = ?, status_note = ?, extra = ?,
  updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
WHERE id = ?;

-- name: GetApplicationByLegacyKey :one
SELECT * FROM applications WHERE legacy_key = ?;

-- name: InsertApplication :exec
INSERT INTO applications (id, legacy_key, company, role, extra) VALUES (?, ?, ?, ?, ?);

-- name: UpdateApplication :exec
UPDATE applications SET extra = ?, current_step_id = ?, updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now') WHERE id = ?;

-- name: ListApplicationSteps :many
SELECT * FROM steps WHERE application_id = ? ORDER BY ord;

-- name: InsertStep :exec
INSERT INTO steps (id, application_id, ord, label, phase) VALUES (?, ?, 1, ?, ?);

-- name: UpdateStep :exec
UPDATE steps SET label = ?, phase = ?, deleted_at = ?, updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now') WHERE id = ?;

-- name: ListApplicationNotes :many
SELECT * FROM notes WHERE application_id = ? ORDER BY id;

-- name: InsertNote :exec
INSERT INTO notes (id, application_id, body) VALUES (?, ?, ?);

-- name: UpdateNote :exec
UPDATE notes SET body = ?, updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now') WHERE id = ?;

-- name: GetActionByLegacyID :one
SELECT * FROM actions WHERE legacy_id = ?;

-- name: InsertAction :exec
INSERT INTO actions (id, legacy_id, kind, ref, payload, status, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?);

-- name: UpdateAction :exec
UPDATE actions SET kind = ?, ref = ?, payload = ?, status = ?, updated_at = ? WHERE id = ?;

-- name: NotifyOnce :exec
INSERT INTO notifications (id, body, ref)
SELECT sqlc.arg(id), sqlc.arg(body), sqlc.arg(ref)
WHERE NOT EXISTS (SELECT 1 FROM notifications n WHERE n.ref = sqlc.arg(ref));

-- name: CountRows :one
SELECT
  (SELECT COUNT(*) FROM sessions) AS sessions,
  (SELECT COUNT(*) FROM jobs) AS jobs,
  (SELECT COUNT(*) FROM job_sightings) AS job_sightings,
  (SELECT COUNT(*) FROM applications) AS applications,
  (SELECT COUNT(*) FROM steps) AS steps,
  (SELECT COUNT(*) FROM notes) AS notes,
  (SELECT COUNT(*) FROM watch_items) AS watch_items,
  (SELECT COUNT(*) FROM actions) AS actions;

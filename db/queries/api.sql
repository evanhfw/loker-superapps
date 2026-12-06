-- name: UpsertActorToken :exec
INSERT INTO actors (name, token_hash) VALUES (?, ?)
ON CONFLICT (name) DO UPDATE SET token_hash = excluded.token_hash, created_at = excluded.created_at, revoked_at = NULL;

-- name: GetActorByTokenHash :one
SELECT name FROM actors WHERE token_hash = ? AND revoked_at IS NULL;

-- name: ListSessions :many
SELECT s.*,
  (SELECT COUNT(*) FROM job_sightings g JOIN jobs j ON j.id = g.job_id AND j.deleted_at IS NULL WHERE g.session_id = s.id) AS job_count,
  (SELECT COUNT(*) FROM job_sightings g JOIN jobs j ON j.id = g.job_id AND j.deleted_at IS NULL WHERE g.session_id = s.id AND g.verdict = 'picked') AS picked_count,
  (SELECT COUNT(*) FROM job_sightings g JOIN jobs j ON j.id = g.job_id AND j.deleted_at IS NULL WHERE g.session_id = s.id AND g.verdict = 'skipped') AS skipped_count
FROM sessions s
WHERE (sqlc.narg(id) IS NULL OR s.id = sqlc.narg(id))
  AND (sqlc.narg(before) IS NULL OR s.id < sqlc.narg(before))
ORDER BY s.id DESC
LIMIT sqlc.arg(lim);

-- name: ListJobs :many
-- With a session, verdict filters apply to that session's sighting.
SELECT sqlc.embed(j), g.verdict AS sighting_verdict, g.verdict_reason AS sighting_reason, g.verdict_rank AS sighting_rank
FROM jobs j
LEFT JOIN job_sightings g ON g.job_id = j.id AND g.session_id = sqlc.narg(session)
WHERE j.deleted_at IS NULL
  AND (sqlc.narg(id) IS NULL OR j.id = sqlc.narg(id))
  AND (sqlc.narg(before) IS NULL OR j.id < sqlc.narg(before))
  AND (sqlc.narg(session) IS NULL OR g.job_id IS NOT NULL)
  AND (sqlc.narg(verdict) IS NULL OR
       COALESCE(CASE WHEN sqlc.narg(session) IS NULL THEN j.verdict ELSE g.verdict END, 'none') = sqlc.narg(verdict))
  AND (sqlc.narg(triage) IS NULL OR COALESCE(j.triage, 'none') = sqlc.narg(triage))
  AND (sqlc.narg(ids) IS NULL OR instr(sqlc.narg(ids), '"' || j.id || '"') > 0)
ORDER BY j.id DESC
LIMIT sqlc.arg(lim);

-- name: ListSightings :many
SELECT * FROM job_sightings WHERE job_id = ? ORDER BY session_id DESC;

-- name: ListWatchItems :many
SELECT sqlc.embed(w),
  CAST(COALESCE((SELECT a.id FROM applications a WHERE a.watch_id = w.id AND a.deleted_at IS NULL ORDER BY a.id LIMIT 1), '') AS TEXT) AS application_id
FROM watch_items w
WHERE w.deleted_at IS NULL
  AND (sqlc.narg(id) IS NULL OR w.id = sqlc.narg(id))
  AND (sqlc.narg(before) IS NULL OR w.id < sqlc.narg(before))
  AND (sqlc.narg(status) IS NULL OR w.status = sqlc.narg(status))
  -- due: pending and not snoozed past that date (snooze_until is the day it is due again).
  AND (sqlc.narg(due_on) IS NULL OR (w.status = 'pending' AND (w.snooze_until IS NULL OR w.snooze_until <= sqlc.narg(due_on))))
ORDER BY w.id DESC
LIMIT sqlc.arg(lim);

-- name: ListApplications :many
SELECT * FROM applications
WHERE deleted_at IS NULL
  AND (sqlc.narg(id) IS NULL OR id = sqlc.narg(id))
  AND (sqlc.narg(before) IS NULL OR id < sqlc.narg(before))
ORDER BY id DESC
LIMIT sqlc.arg(lim);

-- name: ListSteps :many
SELECT * FROM steps WHERE application_id = ? AND deleted_at IS NULL ORDER BY ord, id;

-- name: ListNotes :many
SELECT * FROM notes WHERE application_id = ? AND deleted_at IS NULL ORDER BY id;

-- name: ListDocuments :many
SELECT * FROM documents WHERE application_id = ? AND deleted_at IS NULL ORDER BY id;

-- name: ListEvents :many
SELECT * FROM events
WHERE (sqlc.narg(before) IS NULL OR id < sqlc.narg(before))
  AND (sqlc.narg(type) IS NULL OR type = sqlc.narg(type))
  AND (sqlc.narg(ref) IS NULL OR ref = sqlc.narg(ref))
ORDER BY id DESC
LIMIT sqlc.arg(lim);

-- name: CountJobsByState :many
SELECT COALESCE(verdict, 'none') AS verdict, COALESCE(triage, 'none') AS triage, COUNT(*) AS n
FROM jobs WHERE deleted_at IS NULL GROUP BY 1, 2;

-- name: CountWatchByStatus :many
SELECT status, COUNT(*) AS n FROM watch_items WHERE deleted_at IS NULL GROUP BY status;

-- name: CountApplicationsByPhase :many
SELECT COALESCE(s.phase, 'preparing') AS phase, a.archived_at IS NOT NULL AS archived, COUNT(*) AS n
FROM applications a
LEFT JOIN steps s ON s.id = a.current_step_id AND s.deleted_at IS NULL
WHERE a.deleted_at IS NULL GROUP BY 1, 2;

-- name: CountSessions :one
SELECT COUNT(*) FROM sessions;

-- name: CountEventsSince :many
SELECT type, actor, COUNT(*) AS n FROM events WHERE at >= ? GROUP BY type, actor ORDER BY type, actor;

-- name: SumTokensByDay :many
-- Per server local date, newest first; days without usage are absent.
SELECT CAST(date(created_at, 'localtime') AS TEXT) AS day,
  CAST(SUM(COALESCE(prompt_tokens, 0)) AS INTEGER) AS prompt_tokens,
  CAST(SUM(COALESCE(completion_tokens, 0)) AS INTEGER) AS completion_tokens,
  CAST(SUM(total_tokens) AS INTEGER) AS total_tokens
FROM messages WHERE created_at >= ? AND total_tokens IS NOT NULL
GROUP BY 1 ORDER BY 1 DESC;

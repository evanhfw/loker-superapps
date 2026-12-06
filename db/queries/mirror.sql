-- name: MirrorWatchItems :many
SELECT * FROM watch_items WHERE deleted_at IS NULL ORDER BY id;

-- name: MirrorApplications :many
SELECT sqlc.embed(a), s.label AS stage,
  EXISTS (SELECT 1 FROM steps x WHERE x.application_id = a.id AND x.deleted_at IS NULL) AS has_steps
FROM applications a
LEFT JOIN steps s ON s.id = a.current_step_id AND s.deleted_at IS NULL
WHERE a.deleted_at IS NULL
ORDER BY a.id;

-- name: MirrorNotes :many
SELECT application_id, author, body FROM notes WHERE deleted_at IS NULL ORDER BY id;

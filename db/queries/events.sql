-- name: InsertEvent :exec
INSERT INTO events (id, actor, type, ref, payload) VALUES (?, ?, ?, ?, ?);

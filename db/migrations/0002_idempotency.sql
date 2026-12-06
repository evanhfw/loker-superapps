-- Idempotency-Key of POST requests (docs.md 6.1). Keys are scoped per actor.
CREATE TABLE idempotency_keys (
  actor        TEXT NOT NULL,
  key          TEXT NOT NULL,
  request_hash TEXT NOT NULL,
  status       INTEGER, -- NULL while the first request is still running
  response     BLOB,
  created_at   TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
  PRIMARY KEY (actor, key)
);

-- Tables of docs.md 5.1. IDs are ULIDs (sessions: file name), times are RFC 3339 UTC.
-- Columns marked JSON hold JSON text.

CREATE TABLE sessions (
  id              TEXT PRIMARY KEY,
  created_at      TEXT NOT NULL,
  kind            TEXT NOT NULL,
  stats           TEXT,    -- JSON
  source_counts   TEXT,    -- JSON
  filtered        TEXT,    -- JSON
  digest_md       TEXT,
  backfill_source TEXT,
  session_mtime   INTEGER, -- source file mtime (unix ns), so the scanner skips unchanged files
  verdicts_mtime  INTEGER, -- NULL: no verdicts file ingested
  ingested_at     TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now'))
);

CREATE TABLE jobs (
  rid                INTEGER PRIMARY KEY, -- stable rowid for jobs_fts (implicit rowids may change on VACUUM)
  id                 TEXT NOT NULL UNIQUE,
  url                TEXT NOT NULL UNIQUE,
  source             TEXT,
  external_id        TEXT,
  title              TEXT NOT NULL,
  company            TEXT,
  location           TEXT,
  salary_text        TEXT,
  work_type          TEXT,
  extra              TEXT,    -- string as is; lists as JSON
  score              INTEGER,
  session_id         TEXT REFERENCES sessions(id), -- first session that saw the job
  verdict            TEXT CHECK (verdict IN ('picked', 'skipped')),
  verdict_reason     TEXT,
  verdict_rank       INTEGER,
  verdict_session_id TEXT REFERENCES sessions(id), -- newest session with a verdict wins
  triage             TEXT CHECK (triage IN ('saved', 'rejected')),
  triage_reason      TEXT,
  version     INTEGER NOT NULL DEFAULT 1,
  created_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
  updated_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
  deleted_at  TEXT
);
CREATE INDEX jobs_session ON jobs(session_id);

CREATE TABLE job_sightings (
  job_id         TEXT NOT NULL REFERENCES jobs(id),
  session_id     TEXT NOT NULL REFERENCES sessions(id),
  verdict        TEXT CHECK (verdict IN ('picked', 'skipped')), -- verdict history per session
  verdict_reason TEXT,
  verdict_rank   INTEGER,
  PRIMARY KEY (job_id, session_id)
);
CREATE INDEX job_sightings_session ON job_sightings(session_id);

CREATE VIRTUAL TABLE jobs_fts USING fts5(title, company, content='jobs', content_rowid='rid');

CREATE TRIGGER jobs_fts_insert AFTER INSERT ON jobs BEGIN
  INSERT INTO jobs_fts(rowid, title, company) VALUES (new.rid, new.title, new.company);
END;
CREATE TRIGGER jobs_fts_delete AFTER DELETE ON jobs BEGIN
  INSERT INTO jobs_fts(jobs_fts, rowid, title, company) VALUES ('delete', old.rid, old.title, old.company);
END;
CREATE TRIGGER jobs_fts_update AFTER UPDATE OF rid, title, company ON jobs BEGIN
  INSERT INTO jobs_fts(jobs_fts, rowid, title, company) VALUES ('delete', old.rid, old.title, old.company);
  INSERT INTO jobs_fts(rowid, title, company) VALUES (new.rid, new.title, new.company);
END;

CREATE TABLE watch_items (
  id            TEXT PRIMARY KEY,
  legacy_id     TEXT UNIQUE,
  job_id        TEXT REFERENCES jobs(id),
  company       TEXT NOT NULL,
  role          TEXT NOT NULL,
  url           TEXT,
  type          TEXT,
  location      TEXT,
  salary_text   TEXT,
  deadline      TEXT, -- free text as written, not necessarily a date
  deadline_note TEXT,
  gates         TEXT, -- JSON
  how_to_apply  TEXT,
  flow          TEXT, -- JSON
  why_fit       TEXT,
  gap           TEXT,
  status        TEXT NOT NULL DEFAULT 'pending',
  status_note   TEXT,
  snooze_until  TEXT,
  extra         TEXT, -- JSON: unmapped source fields
  version     INTEGER NOT NULL DEFAULT 1,
  created_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
  updated_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
  deleted_at  TEXT
);

CREATE TABLE applications (
  id              TEXT PRIMARY KEY,
  legacy_key      TEXT UNIQUE, -- company|role
  company         TEXT NOT NULL,
  role            TEXT NOT NULL,
  url             TEXT,
  watch_id        TEXT REFERENCES watch_items(id),
  job_id          TEXT REFERENCES jobs(id),
  current_step_id TEXT REFERENCES steps(id) DEFERRABLE INITIALLY DEFERRED,
  archived_at     TEXT,
  lesson          TEXT,
  extra           TEXT, -- JSON: unmapped source fields
  version     INTEGER NOT NULL DEFAULT 1,
  created_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
  updated_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
  deleted_at  TEXT
);

CREATE TABLE steps (
  id             TEXT PRIMARY KEY,
  application_id TEXT NOT NULL REFERENCES applications(id),
  ord            INTEGER NOT NULL,
  label          TEXT NOT NULL,
  phase          TEXT NOT NULL CHECK (phase IN ('applied', 'test', 'interview', 'offer')),
  done_at        TEXT,
  version     INTEGER NOT NULL DEFAULT 1,
  created_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
  updated_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
  deleted_at  TEXT
);
CREATE INDEX steps_application ON steps(application_id, ord);

CREATE TABLE notes (
  id             TEXT PRIMARY KEY,
  application_id TEXT NOT NULL REFERENCES applications(id),
  author         TEXT,
  body           TEXT NOT NULL,
  version     INTEGER NOT NULL DEFAULT 1,
  created_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
  updated_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
  deleted_at  TEXT
);
CREATE INDEX notes_application ON notes(application_id);

CREATE TABLE documents (
  id             TEXT PRIMARY KEY,
  application_id TEXT NOT NULL REFERENCES applications(id),
  kind           TEXT NOT NULL,
  source_path    TEXT,
  resume_id      TEXT,
  status         TEXT NOT NULL DEFAULT 'draf' CHECK (status IN ('draf', 'terbit')),
  version     INTEGER NOT NULL DEFAULT 1,
  created_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
  updated_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
  deleted_at  TEXT
);
CREATE INDEX documents_application ON documents(application_id);

CREATE TABLE threads (
  id                TEXT PRIMARY KEY,
  ref               TEXT NOT NULL, -- job:<id>, watch:<id>, app:<id> or umum
  hermes_session_id TEXT,
  version     INTEGER NOT NULL DEFAULT 1,
  created_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
  updated_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
  deleted_at  TEXT
);

CREATE TABLE messages (
  id         TEXT PRIMARY KEY,
  thread_id  TEXT NOT NULL REFERENCES threads(id),
  role       TEXT NOT NULL,
  content    TEXT NOT NULL DEFAULT '',
  status     TEXT NOT NULL,
  cost_usd   REAL,
  tool_steps TEXT, -- JSON
  version     INTEGER NOT NULL DEFAULT 1,
  created_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
  updated_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
  deleted_at  TEXT
);
CREATE INDEX messages_thread ON messages(thread_id, id);

CREATE TABLE actions (
  id           TEXT PRIMARY KEY,
  legacy_id    TEXT UNIQUE,
  kind         TEXT NOT NULL CHECK (kind IN ('write_cv', 'write_cover_letter', 'publish_resume', 'fetch_jd', 'set_status')),
  ref          TEXT,
  payload      TEXT, -- JSON
  status       TEXT NOT NULL,
  requested_by TEXT,
  decided_by   TEXT,
  decided_at   TEXT,
  version     INTEGER NOT NULL DEFAULT 1,
  created_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
  updated_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
  deleted_at  TEXT
);

CREATE TABLE notifications (
  id      TEXT PRIMARY KEY,
  body    TEXT NOT NULL,
  ref     TEXT,
  read_at TEXT,
  version     INTEGER NOT NULL DEFAULT 1,
  created_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
  updated_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
  deleted_at  TEXT
);

CREATE TABLE events (
  id      TEXT PRIMARY KEY,
  at      TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
  actor   TEXT NOT NULL,
  type    TEXT NOT NULL,
  ref     TEXT,
  payload TEXT -- JSON
);
CREATE TRIGGER events_no_update BEFORE UPDATE ON events BEGIN
  SELECT RAISE(ABORT, 'events is append-only');
END;
CREATE TRIGGER events_no_delete BEFORE DELETE ON events BEGIN
  SELECT RAISE(ABORT, 'events is append-only');
END;

CREATE TABLE tasks (
  id        TEXT PRIMARY KEY,
  kind      TEXT NOT NULL,
  ref       TEXT,
  payload   TEXT, -- JSON
  status    TEXT NOT NULL DEFAULT 'queued' CHECK (status IN ('queued', 'running', 'done', 'failed')),
  attempts  INTEGER NOT NULL DEFAULT 0,
  run_after TEXT,
  error     TEXT,
  version     INTEGER NOT NULL DEFAULT 1,
  created_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
  updated_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
  deleted_at  TEXT
);
CREATE INDEX tasks_queue ON tasks(status, run_after);

CREATE TABLE actors (
  name       TEXT PRIMARY KEY, -- evan, hermes, cron
  token_hash TEXT UNIQUE,      -- SHA-256
  created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
  revoked_at TEXT
);

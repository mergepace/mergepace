-- The locks one server copy at a time holds (claims.go), as rows instead of
-- advisory locks on an open connection, so a copy needs no connection to
-- keep them:
--   * lock_sessions: one row per running copy that holds a lock. The copy
--     moves expires on while it runs; past it the row may be deleted by
--     anyone, and never comes back (a copy that finds it gone starts a new
--     one). Times are the database's own clock.
--   * copy_locks: the locks, each held by one session. They go with their
--     session, so a copy that stops lets go of all of them at once.
CREATE TABLE IF NOT EXISTS lock_sessions (
	id      text PRIMARY KEY,
	expires timestamptz NOT NULL
);
CREATE INDEX IF NOT EXISTS lock_sessions_expires ON lock_sessions (expires);
CREATE TABLE IF NOT EXISTS copy_locks (
	key     bigint PRIMARY KEY,
	session text NOT NULL REFERENCES lock_sessions (id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS copy_locks_session ON copy_locks (session);
-- Copies of versions before this one hold advisory locks and don't read the
-- tables above. locks marks a copy that does (SeeCopy); while one without it
-- runs, and until this time after the update (a move back to the version
-- before), copies hold both kinds.
ALTER TABLE worker_copies ADD COLUMN IF NOT EXISTS locks boolean NOT NULL DEFAULT false;
CREATE TABLE IF NOT EXISTS lock_both (
	one   boolean PRIMARY KEY DEFAULT true CHECK (one),
	until timestamptz NOT NULL
);
INSERT INTO lock_both (until) VALUES (now() + interval '1 hour') ON CONFLICT DO NOTHING;

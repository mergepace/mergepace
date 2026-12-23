-- A quarantined test's runs on the default branch (#331), so its flaky
-- test issue can close by itself once the test stops failing there.
-- last_red_at is when the test's CI job last failed on the default branch
-- (NULL: not since it was listed); quiet_runs counts the job's passing
-- runs there since, and quiet_last_run is the newest run counted, so a
-- run delivered twice counts once. Only the code host's own check results
-- write them, never text from an issue or a comment.
ALTER TABLE quarantine ADD COLUMN IF NOT EXISTS last_red_at timestamptz;
ALTER TABLE quarantine ADD COLUMN IF NOT EXISTS quiet_runs integer NOT NULL DEFAULT 0;
ALTER TABLE quarantine ADD COLUMN IF NOT EXISTS quiet_last_run bigint NOT NULL DEFAULT 0;

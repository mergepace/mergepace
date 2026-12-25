-- What a task's history names when tests fail (#26): "Tests failed: TestX
-- and 2 more". Both tables are outside text cut to a safe length
-- (events.FailedName) and shown as text only. They go with the
-- repository's data ("Delete this organization's data"); the writer keeps
-- 400 days and at most a cap per repository.
--
-- failed_name_jobs: each CI job that failed, from its workflow_job
-- delivery, by its ID on the git host (the same ID quarantine_reads keeps
-- its failed tests by). tests are up to 3 test names read for it, when
-- Mergepace read them (none: the job's name is shown instead);
-- test_count is how many tests it named in all.
CREATE TABLE IF NOT EXISTS failed_name_jobs (
	repo        text NOT NULL,
	job_id      bigint NOT NULL,
	run_id      bigint NOT NULL,
	run_attempt integer NOT NULL,
	sha         text NOT NULL DEFAULT '',
	job_name    text NOT NULL DEFAULT '',
	tests       text[] NOT NULL DEFAULT '{}',
	test_count  integer NOT NULL DEFAULT 0,
	saved_at    timestamptz NOT NULL,
	PRIMARY KEY (repo, job_id)
);
CREATE INDEX IF NOT EXISTS failed_name_jobs_run ON failed_name_jobs (repo, run_id, run_attempt);
CREATE INDEX IF NOT EXISTS failed_name_jobs_saved ON failed_name_jobs (repo, saved_at);

-- failed_name_runs: each failed run attempt of a pull request, from its
-- workflow_run delivery: its name and time are the ci_failed event's, so
-- the history finds the jobs of the failure it shows.
CREATE TABLE IF NOT EXISTS failed_name_runs (
	repo        text NOT NULL,
	run_id      bigint NOT NULL,
	run_attempt integer NOT NULL,
	pr          integer NOT NULL,
	run_name    text NOT NULL DEFAULT '',
	sha         text NOT NULL DEFAULT '',
	failed_at   timestamptz NOT NULL,
	PRIMARY KEY (repo, run_id, run_attempt, pr)
);
CREATE INDEX IF NOT EXISTS failed_name_runs_pr ON failed_name_runs (repo, pr, failed_at);
CREATE INDEX IF NOT EXISTS failed_name_runs_saved ON failed_name_runs (repo, failed_at);

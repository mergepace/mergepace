-- Issues put back as tasks (reopened, or given the task label again), and
-- when (#1210). A pull request merged before the reopen no longer counts as
-- having done the task (internal/route, doneelsewhere.go), on every server
-- copy and after a restart: the router used to keep this in memory only.
-- The writer deletes rows older than the merged list's window (a day) and
-- keeps at most the router's cap per repository.
CREATE TABLE IF NOT EXISTS reopened_issues (
	repo        text NOT NULL,
	number      integer NOT NULL,
	reopened_at timestamptz NOT NULL,
	PRIMARY KEY (repo, number)
);
CREATE INDEX IF NOT EXISTS reopened_issues_at ON reopened_issues (repo, reopened_at);

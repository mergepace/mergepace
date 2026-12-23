-- The apps whose check suites stay queued with no check runs in a
-- repository (#169): some apps make a suite on every push and build
-- nothing for it, so the merge check would wait 10 minutes on each head
-- for checks that never come. Once such a suite has stayed empty that long
-- the app is noted here, and its empty queued suites no longer count as CI
-- still running in that repository; any check run from the app removes the
-- note. The app's ID, slug and name only (to say which app isn't waited
-- for). Keyed as ci_runs: the repository in lower case and the git host's
-- address; "Delete this organization's data" deletes them by repository.
CREATE TABLE IF NOT EXISTS ci_noruns (
	host     text NOT NULL,
	repo     text NOT NULL,
	app_id   bigint NOT NULL,
	slug     text NOT NULL DEFAULT '',
	name     text NOT NULL DEFAULT '',
	noted_at timestamptz NOT NULL,
	PRIMARY KEY (repo, host, app_id)
);

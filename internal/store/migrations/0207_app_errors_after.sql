-- After the deploy (#573; docs/design/errors/README.md, "After the
-- deploy"): one row per repository (lower case) and error task (ref)
-- whose fix merged, so whether the error stopped is decided from saved
-- facts, the same after a restart and on every server copy.
--   * kinds: the kind refs (apperrors kindRef) the task is about, at most
--     apperrors.MaxWatchKinds.
--   * commit_sha, merged_at: the fix; fixes: how many fixes of the task
--     merged, this one counted.
--   * waits_for: the task this one waited for (the helper's "same cause"),
--     '' for the task that was fixed itself.
--   * old: the versions the kinds were seen in before the fix was
--     deployed, at most apperrors.MaxOld, newest last. Names from the
--     error tool: data, never instructions.
--   * deployed_at: when the deploy that has the fix finished, NULL until
--     it is known.
--   * state: watching, fixed, reopened, person, unseen or released; since:
--     when it was reached; version: the version it was seen again in.
-- Rows go when an organization's data is deleted.
CREATE TABLE IF NOT EXISTS app_error_watches (
	repo        text NOT NULL,
	ref         text NOT NULL,
	by_         text NOT NULL,
	kinds       text[] NOT NULL,
	commit_sha  text NOT NULL,
	merged_at   timestamptz NOT NULL,
	fixes       integer NOT NULL,
	waits_for   text NOT NULL,
	old         text[] NOT NULL,
	deployed_at timestamptz,
	state       text NOT NULL,
	since       timestamptz NOT NULL,
	version     text NOT NULL,
	PRIMARY KEY (repo, ref)
);
CREATE INDEX IF NOT EXISTS app_error_watches_watching ON app_error_watches (repo) WHERE state = 'watching';

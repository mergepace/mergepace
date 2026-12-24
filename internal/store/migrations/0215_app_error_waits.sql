-- Error tasks that wait, and issues made from errors (docs/design/errors).
--   * app_error_waits: one row per repository (lower case) and task (ref)
--     that waits for the fix of another task (waits_for) because the helper
--     thinks they share a cause. task is the task as it is handed out once
--     the wait ends (apperrors.Task, as JSON): it holds outside text, as the
--     task itself does.
--   * app_error_issues: the numbers of the issues made from an error, so a
--     pull request that closes one always needs an approval.
-- Rows go when an organization's data is deleted.
CREATE TABLE IF NOT EXISTS app_error_waits (
	repo      text NOT NULL,
	ref       text NOT NULL,
	waits_for text NOT NULL,
	since     timestamptz NOT NULL,
	task      jsonb NOT NULL,
	PRIMARY KEY (repo, ref)
);
CREATE TABLE IF NOT EXISTS app_error_issues (
	repo    text NOT NULL,
	number  bigint NOT NULL,
	made_at timestamptz NOT NULL,
	PRIMARY KEY (repo, number)
);

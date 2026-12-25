-- The Mergepace task a report's case made (docs/design/operator/README.md,
-- "Report a problem"; #866, #1099), in a row of its own: the case links to
-- its issue even when the operator's log line about it couldn't be saved.
--
-- operator_case_tasks: one row per case that made a task.
--   case_id  the case, deleted with it
--   issue    the issue's number in the server's own repository
--   at       when it was opened
CREATE TABLE IF NOT EXISTS operator_case_tasks (
    case_id bigint      PRIMARY KEY REFERENCES operator_cases (id) ON DELETE CASCADE,
    issue   integer     NOT NULL CHECK (issue > 0),
    at      timestamptz NOT NULL
);

-- The tasks made before this table, from their log lines (the newest one
-- of each case, as the page read them).
INSERT INTO operator_case_tasks (case_id, issue, at)
SELECT DISTINCT ON (l.case_id) l.case_id, substring(l.why FROM '^Mergepace task #([1-9][0-9]{0,8})$')::integer, l.at
FROM operator_log l JOIN operator_cases c ON c.id = l.case_id
WHERE l.what = 'Made it a Mergepace task' AND l.why ~ '^Mergepace task #[1-9][0-9]{0,8}$'
ORDER BY l.case_id, l.id DESC
ON CONFLICT (case_id) DO NOTHING;

-- One workspace's log, newest first, read a page at a time from the index
-- instead of sorting all its lines; it covers what operator_log_owner did.
CREATE INDEX IF NOT EXISTS operator_log_owner_id ON operator_log (owner, id DESC) WHERE owner <> '';
DROP INDEX IF EXISTS operator_log_owner;

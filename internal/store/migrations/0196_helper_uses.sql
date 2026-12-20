-- The other uses of the helper (docs/design/recovery/README.md, "Other
-- uses of the helper"; #274): the suggestions the helper gives, each
-- waiting for a person to apply or skip it, and the last weekly run of each
-- use per repository, so a restart or another server copy starts from what
-- is saved and never asks the helper twice in one week.
--
-- helper_uses: one row per suggestion, or per weekly run.
--   repo        lower-case owner/name
--   use         helperuse.Use: token_report, task_files, approver_summary or
--               prompt_suggestions
--   state       waiting, applied or skipped for a suggestion; run for the
--               use's last weekly run in the repository (one row per
--               repository and use, the partial unique index)
--   made        when the suggestion was made, or when the run ran
--   change      the suggestion (helperuse.Change: a setting or role-text
--               change and the numbers behind it, a task's files, an
--               approver summary); '{}' for a run. The helper's own words:
--               display only, never read as rules
--   decided_by  the person who applied or skipped it ('' while waiting)
--   decided     when (NULL while waiting)
CREATE TABLE IF NOT EXISTS helper_uses (
    id         bigserial PRIMARY KEY,
    repo       text        NOT NULL,
    use        text        NOT NULL,
    state      text        NOT NULL,
    made       timestamptz NOT NULL,
    change     jsonb       NOT NULL DEFAULT '{}',
    decided_by text        NOT NULL DEFAULT '',
    decided    timestamptz
);
CREATE UNIQUE INDEX IF NOT EXISTS helper_uses_run ON helper_uses (repo, use) WHERE state = 'run';
CREATE INDEX IF NOT EXISTS helper_uses_list ON helper_uses (repo, use, state, made DESC);
CREATE INDEX IF NOT EXISTS helper_uses_decided ON helper_uses (decided) WHERE decided IS NOT NULL;

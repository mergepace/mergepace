-- Recovery when work stops (docs/design/recovery/README.md; #137).
--
-- recovery_checks: one row per check of a repository's stuck work, so a
-- restart or another server copy never asks the helper twice or acts twice.
--   repo       lower-case owner/name
--   opened     when the check was opened; closed when it ended (NULL: open)
--   due        the earliest the repository's next check may open: opened
--              plus Recover after as it was set when this one opened, saved
--              so a restart, another copy or a later change of the setting
--              never brings the next check sooner
--   stuck_key  recovery.StuckKey of the facts it was opened on
--   helper     rules, hosted, model or agent; connection: the connection's
--              ID for model and agent ("" otherwise)
--   answer     the helper's raw answer, cut to 8,000 bytes (display only)
--   action, target, sure: the checked answer (recovery.Check)
--   decision   act, tell or none; result: what the action did, in words
-- At most one check is open per repository (the partial unique index).
CREATE TABLE IF NOT EXISTS recovery_checks (
    id         bigserial PRIMARY KEY,
    repo       text        NOT NULL,
    opened     timestamptz NOT NULL,
    closed     timestamptz,
    due        timestamptz NOT NULL,
    stuck_key  text        NOT NULL DEFAULT '',
    helper     text        NOT NULL DEFAULT '',
    connection text        NOT NULL DEFAULT '',
    answer     text        NOT NULL DEFAULT '',
    action     text        NOT NULL DEFAULT '',
    target     text        NOT NULL DEFAULT '',
    sure       text        NOT NULL DEFAULT '',
    decision   text        NOT NULL DEFAULT '',
    result     text        NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX IF NOT EXISTS recovery_checks_open ON recovery_checks (repo) WHERE closed IS NULL;
CREATE INDEX IF NOT EXISTS recovery_checks_repo_opened ON recovery_checks (repo, opened DESC);

-- recovery_tries: each safe action tried, once per action, target and
-- condition (recovery.TryKey), saved before the action runs.
CREATE TABLE IF NOT EXISTS recovery_tries (
    repo text        NOT NULL,
    key  text        NOT NULL,
    at   timestamptz NOT NULL,
    PRIMARY KEY (repo, key)
);

-- recovery_counts: actions a day per repository (kind 'actions', owner the
-- lower-case repository) and checks a month per model connection (kind
-- 'checks', owner the connection's ID), so the caps hold across copies.
CREATE TABLE IF NOT EXISTS recovery_counts (
    kind   text    NOT NULL,
    owner  text    NOT NULL,
    period date    NOT NULL,
    n      integer NOT NULL,
    PRIMARY KEY (kind, owner, period)
);

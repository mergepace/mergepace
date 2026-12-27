-- Interrupted tasks (#1467; docs/design/resume/README.md, section 3): a
-- run stopped (credits, a time limit, a crash) while it held a claim on
-- the task, with no hand-off and no pull request. While a row is kept the
-- task's files stay held for its continuation and the task goes first
-- among the tasks of its label; the stop isn't counted as a claim given
-- back. in_a_row counts the stops in a row with the same head (nothing new
-- pushed): at 3 a person decides. One row per (repo, task), both in lower
-- case: a later stop of the same task replaces it, its count carried on in
-- the same statement, so two server copies count the same. The row ends
-- when a pull request for the task opens, its issue closes, a claim on it
-- is given back or a person hands it out again; a save trims rows older
-- than the longest keep and the oldest past a cap.
CREATE TABLE IF NOT EXISTS interrupted_tasks (
    repo       text        NOT NULL,
    task       text        NOT NULL,
    start_id   text        NOT NULL DEFAULT '',
    account    text        NOT NULL DEFAULT '',
    agent      text        NOT NULL DEFAULT '',
    why        text        NOT NULL DEFAULT '',
    head       text        NOT NULL DEFAULT '',
    work_saved timestamptz,
    paths      text[]      NOT NULL DEFAULT '{}',
    saved_at   timestamptz NOT NULL,
    in_a_row   integer     NOT NULL DEFAULT 1,
    PRIMARY KEY (repo, task)
);
CREATE INDEX IF NOT EXISTS interrupted_tasks_newest ON interrupted_tasks (repo, saved_at DESC);

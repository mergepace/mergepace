-- Tasks Mergepace writes for a planner run (tasks design, "One task format",
-- "Mergepace writes the planner's tasks"; #625): the row is saved before the
-- task is written, so a task Mergepace's own account opened counts as a task
-- only while the start was a planner's, Mergepace wrote it for that start
-- and its text is still the one saved here.
--
-- planner_tasks: one row per task one start asked for.
--   repo       lower-case owner/name
--   start_id   the planner start the task was written for
--   role       the start's role when the row was saved (always 'planner':
--              a start of another role saves none)
--   title      the task's title (one row per start and title: a retry finds
--              it, the same title with other text is refused)
--   text_key   the hash of the text Mergepace writes (route.TextKey); when
--              Mergepace edits the task, the new hash is saved first
--   ref        the task's ref once it is written ('' until then)
--   saved_at   when the row was saved; changed_at when it last changed
CREATE TABLE IF NOT EXISTS planner_tasks (
    repo       text        NOT NULL,
    start_id   text        NOT NULL,
    role       text        NOT NULL,
    title      text        NOT NULL,
    text_key   text        NOT NULL,
    ref        text        NOT NULL DEFAULT '',
    saved_at   timestamptz NOT NULL,
    changed_at timestamptz NOT NULL,
    PRIMARY KEY (repo, start_id, title)
);
-- One row per written task: a ref is never claimed by two starts.
CREATE UNIQUE INDEX IF NOT EXISTS planner_tasks_ref ON planner_tasks (repo, ref) WHERE ref <> '';
CREATE INDEX IF NOT EXISTS planner_tasks_changed ON planner_tasks (repo, changed_at);

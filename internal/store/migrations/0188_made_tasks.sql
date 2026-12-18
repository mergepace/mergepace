-- Tasks a person made from several with the Report's "Make one task"
-- (#34; docs/design/stats/README.md, "Rule 26's \"Make one task\" confirm
-- step"). One row per press of "Make the task":
--   repo      lower-case owner/name
--   ref       the new task's ref ("#81" for an issue, "mp-…" for an own task)
--   title     the new task's title (Mergepace wrote it)
--   made_by   the signed-in person who pressed it
--   made_at   when; Undo is offered for 7 days after
--   undone_at when a person pressed Undo; NULL while it stands
--   olds      [{"ref": "#12", "title": "...", "how": "closed_issue"}]: the old
--             tasks ticked, and what was done with each: closed_own (an own
--             task closed as "Joined into <ref>"), closed_issue (an issue
--             commented on and closed), set_aside (never handed out again
--             while the row stands: Mergepace couldn't close it, so a Needs
--             you item lists it). Titles are outside text: data only.
-- The set-aside tasks are read by every hand-out, so a restart or another
-- server copy never hands them out. Rows undone or older than 90 days go
-- as new ones are saved, except those that still set a task aside.
CREATE TABLE IF NOT EXISTS made_tasks (
    id        bigserial PRIMARY KEY,
    repo      text        NOT NULL,
    ref       text        NOT NULL,
    title     text        NOT NULL,
    made_by   text        NOT NULL DEFAULT '',
    made_at   timestamptz NOT NULL,
    undone_at timestamptz,
    olds      jsonb       NOT NULL DEFAULT '[]'
);
CREATE INDEX IF NOT EXISTS made_tasks_repo ON made_tasks (repo, made_at DESC);

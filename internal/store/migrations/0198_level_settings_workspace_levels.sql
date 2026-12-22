-- Values the workspace sets on a repository (docs/design/workspace/README.md,
-- "In the code"; #232): a repository's row for a setting keeps, next to its
-- own value and lock, the value and lock the workspace set on it and who set
-- it. internal/levels resolves them where a project's values sit today, so
-- a locked or only-stricter project value copied down later (#326) keeps its
-- meaning: "Set by the workspace", or "Set by the workspace, may be made
-- stricter".
--   * workspace_set_by: '' when the workspace set nothing here, else
--     'workspace'. No check: a setter this binary doesn't know (written by a
--     newer one) is read as the strictest, never refused at write time.
--   * workspace_value: the workspace's value, NULL for none.
--   * workspace_lock: 'open', 'locked' or 'stricter'; an unknown one is read
--     as locked.
-- Only adds columns with defaults that mean "the workspace set nothing", so
-- every row resolves as before. Safe to run again.

ALTER TABLE level_settings ADD COLUMN IF NOT EXISTS workspace_set_by text NOT NULL DEFAULT '';
ALTER TABLE level_settings ADD COLUMN IF NOT EXISTS workspace_value jsonb;
ALTER TABLE level_settings ADD COLUMN IF NOT EXISTS workspace_lock text NOT NULL DEFAULT 'open';

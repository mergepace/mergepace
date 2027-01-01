-- Decisions for a whole workspace (#1547; docs/design/knowledge/README.md,
-- "Decisions for a workspace"): a decision holds for one repository, as
-- before, or for every repository of one workspace, kept by the
-- workspace's ID.
--   * workspace_id is NULL for a repository's decision: every row saved
--     before this stays one, unchanged;
--   * a workspace's decision has repo '' and issue 0: it answers no
--     repository's issue;
--   * it goes with its workspace (ON DELETE CASCADE) and stays with it when
--     a code account moves to another workspace, since it names no account;
--   * its limits (internal/decisions) are counted for the workspace on its
--     own, as a repository's are.
-- Only adds a column, its link to workspaces and an index. Safe to run
-- again. The link is added only where the workspaces table is (always, on
-- a server: a test that leaves it out runs the rest alone).
ALTER TABLE decisions ADD COLUMN IF NOT EXISTS workspace_id uuid;
DO $$
BEGIN
    IF to_regclass('workspaces') IS NOT NULL AND NOT EXISTS (
        SELECT 1 FROM pg_constraint WHERE conrelid = 'decisions'::regclass AND conname = 'decisions_workspace_id_fkey') THEN
        ALTER TABLE decisions ADD CONSTRAINT decisions_workspace_id_fkey
            FOREIGN KEY (workspace_id) REFERENCES workspaces(id) ON DELETE CASCADE;
    END IF;
END $$;
CREATE INDEX IF NOT EXISTS decisions_workspace_time ON decisions (workspace_id, created DESC, id DESC) WHERE workspace_id IS NOT NULL;

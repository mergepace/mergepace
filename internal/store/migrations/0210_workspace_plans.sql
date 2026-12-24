-- One plan per workspace (#804; docs/design/workspace/README.md, "Moving
-- today's data across", step 5). Each code account still keeps the plan
-- its own subscription gives it (org_plans), and its own merge counts and
-- grace (org_month_merges, org_cap_grace): read for a workspace, the
-- counts of its accounts are added together and the earliest grace start
-- counts, so a source that moves takes this month's counts with it.
-- workspace_plans is which account's plan the workspace uses:
--   workspace_id  the workspace
--   org           lower-case login of the account whose plan it keeps
--   kept_at       when it was kept
-- Decided (owner, 2026-12-24): the workspace keeps the highest plan (a
-- paid one before an unpaid one, then the biggest cap, no cap the
-- biggest; then the login); with two paid plans it follows the one it
-- kept; when that one ends while another is paid, the other takes over.
-- This fills it from the plans saved today, the same choice as
-- plans.Keep with nothing kept before. Safe to run again: a workspace
-- that already keeps one is left as it is.
-- Workspaces are there on every server by now (0197); the checks below
-- only let a test that runs the migrations out of order make the table.
CREATE TABLE IF NOT EXISTS workspace_plans (
    workspace_id uuid        PRIMARY KEY,
    org          text        NOT NULL,
    kept_at      timestamptz NOT NULL DEFAULT now()
);

DO $$
BEGIN
    IF to_regclass('workspaces') IS NOT NULL AND NOT EXISTS (
        SELECT 1 FROM pg_constraint WHERE conrelid = 'workspace_plans'::regclass AND conname = 'workspace_plans_workspace_id_fkey') THEN
        ALTER TABLE workspace_plans ADD CONSTRAINT workspace_plans_workspace_id_fkey
            FOREIGN KEY (workspace_id) REFERENCES workspaces (id) ON DELETE CASCADE;
    END IF;
    IF to_regclass('workspace_sources') IS NOT NULL THEN
        INSERT INTO workspace_plans (workspace_id, org)
        SELECT DISTINCT ON (l.org_id) l.org_id, p.org
        FROM org_plans p
        JOIN host_owners h ON h.owner_login <> '' AND lower(h.owner_login) = p.org
        JOIN workspace_sources l ON l.host = h.host AND l.owner_id = h.owner_id
        ORDER BY l.org_id, p.paid DESC, (p.merges_per_month <= 0) DESC, p.merges_per_month DESC, p.org COLLATE "C"
        ON CONFLICT (workspace_id) DO NOTHING;
    END IF;
END $$;

-- A project's shared budget becomes a workspace budget for the same
-- repositories (#805; docs/design/workspace/README.md, "Moving today's data
-- across", step 3: "A project's shared budget becomes a workspace shared
-- budget for exactly its repositories, with this period's spend and open
-- reservations kept").
--
-- workspace_budgets is one shared budget of a workspace:
--   id            the budget's ID: the project's it was moved from, so the
--                 open reservations made in that project (project_key)
--                 still count in it
--   workspace_id  the workspace
--   name          what people call it: the project's name at the move
--   budgets       the budgets, as level_settings kept them (settings.Budgets)
--   version       counts its changes, as level_settings' versions do
--   moved_from    'project' for one moved from a project
-- workspace_budget_repos is which repositories share it, by their stable
-- IDs. A repository added to the project later doesn't join it; one whose
-- code account leaves the workspace doesn't count in it (the reads join
-- workspace_sources, as a repository's project did).
--
-- What moves, in this one transaction, safe to run again:
--   1. every project's usage_budgets row that sets budgets (with its
--      workspace known) becomes a workspace budget, with the project's
--      repositories now;
--   2. its usage buckets move from level kind 'project' to 'shared', the
--      same key, added to any there, so this period's spend is kept;
--   3. the project's row is removed and one history entry says where it
--      went (a project takes no new value of this kind: the save refuses);
--   4. the settings version moves on, so every copy reads the chains again.
-- A project row with no budgets (not set, or set to none) has nothing to
-- move and is removed the same way, with its history entry, so no project
-- keeps a usage_budgets value. Its lock goes with it: a lock at a project
-- only kept its repositories' own budgets from counting, so without it
-- they count again (stricter, never looser).
CREATE TABLE IF NOT EXISTS workspace_budgets (
    id               uuid        PRIMARY KEY,
    workspace_id     uuid        NOT NULL,
    name             text        NOT NULL DEFAULT '',
    budgets          jsonb       NOT NULL,
    version          bigint      NOT NULL DEFAULT 1 CHECK (version > 0),
    moved_from       text        NOT NULL DEFAULT '',
    updated_by_id    text        NOT NULL DEFAULT '',
    updated_by_login text        NOT NULL DEFAULT '',
    updated_at       timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS workspace_budgets_workspace ON workspace_budgets (workspace_id);

CREATE TABLE IF NOT EXISTS workspace_budget_repos (
    budget_id uuid NOT NULL REFERENCES workspace_budgets (id) ON DELETE CASCADE,
    host      text NOT NULL,
    repo_id   text NOT NULL,
    repo_name text NOT NULL DEFAULT '',
    PRIMARY KEY (budget_id, host, repo_id)
);
CREATE INDEX IF NOT EXISTS workspace_budget_repos_repo ON workspace_budget_repos (host, repo_id);

-- Workspaces are there on every server by now (0197); the checks below
-- only let a test that runs the migrations out of order make the tables.
DO $$
BEGIN
    IF to_regclass('workspaces') IS NULL OR to_regclass('workspace_sources') IS NULL THEN
        RETURN;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid = 'workspace_budgets'::regclass
            AND conname = 'workspace_budgets_workspace_id_fkey') THEN
        ALTER TABLE workspace_budgets ADD CONSTRAINT workspace_budgets_workspace_id_fkey
            FOREIGN KEY (workspace_id) REFERENCES workspaces (id) ON DELETE CASCADE;
    END IF;

    -- The project rows that move: every usage_budgets row at a project. A
    -- project's workspace is the one it was made in, else the one its code
    -- account is linked to. sets: it sets budgets for a workspace. A project
    -- with budgets and no workspace applied to no repository (a repository's
    -- project counts only in the workspace its account is linked to), so
    -- there is nothing to move: its row goes, with its history entry.
    DROP TABLE IF EXISTS workspace_budgets_moving;
    CREATE TEMPORARY TABLE workspace_budgets_moving ON COMMIT DROP AS
    SELECT l.level_key AS project_id, l.value, l.lock, l.version, coalesce(p.name, '') AS name, w.id AS workspace_id,
        w.id IS NOT NULL AND jsonb_typeof(l.value) = 'array' AND jsonb_array_length(l.value) > 0 AS sets
    FROM level_settings l
    LEFT JOIN projects p ON p.id::text = lower(l.level_key)
    LEFT JOIN LATERAL (SELECT coalesce(p.org_id, (SELECT s.org_id FROM workspace_sources s
            WHERE s.host = p.host AND s.owner_id = p.owner_id)) AS id) w ON true
    WHERE l.level_kind = 'project' AND l.setting = 'usage_budgets';

    INSERT INTO workspace_budgets (id, workspace_id, name, budgets, moved_from, updated_by_id, updated_by_login)
    SELECT project_id::uuid, workspace_id, name, value, 'project', 'mergepace:server', 'server'
    FROM workspace_budgets_moving WHERE sets
    ON CONFLICT (id) DO NOTHING;

    INSERT INTO workspace_budget_repos (budget_id, host, repo_id, repo_name)
    SELECT r.project_id, r.host, r.repo_id, r.repo_name
    FROM project_repos r JOIN workspace_budgets_moving m ON m.sets AND r.project_id::text = lower(m.project_id)
    ON CONFLICT DO NOTHING;

    -- This period's spend: the project's buckets go to the workspace budget,
    -- added to any already there.
    INSERT INTO usage_buckets (level_kind, level_key, tier, bucket, reported, assumed)
    SELECT 'shared', lower(b.level_key), b.tier, b.bucket, sum(b.reported), sum(b.assumed)
    FROM usage_buckets b JOIN workspace_budgets_moving m ON m.sets AND lower(b.level_key) = lower(m.project_id)
    WHERE b.level_kind = 'project'
    GROUP BY lower(b.level_key), b.tier, b.bucket
    ON CONFLICT (level_kind, lower(level_key), tier, bucket) DO UPDATE SET
        reported = usage_buckets.reported + EXCLUDED.reported, assumed = usage_buckets.assumed + EXCLUDED.assumed;

    DELETE FROM usage_buckets b USING workspace_budgets_moving m
    WHERE b.level_kind = 'project' AND m.sets AND lower(b.level_key) = lower(m.project_id);

    -- One history entry for each moved value, then the project's row goes.
    INSERT INTO level_settings_history (level_kind, level_key, setting, version, value_before, lock_before, by_id, by_login, summary)
    SELECT 'project', m.project_id, 'usage_budgets', m.version + 1, m.value, m.lock, 'mergepace:server', 'server',
        CASE WHEN m.sets THEN 'Moved to a workspace budget for the same repositories when projects became groups'
            ELSE 'Removed when projects became groups: projects no longer hold settings' END
    FROM workspace_budgets_moving m
    ON CONFLICT DO NOTHING;

    DELETE FROM level_settings l USING workspace_budgets_moving m
    WHERE l.level_kind = 'project' AND l.setting = 'usage_budgets' AND l.level_key = m.project_id;

    UPDATE settings_version SET version = version + 1 WHERE EXISTS (SELECT 1 FROM workspace_budgets_moving);
END $$;

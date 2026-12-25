-- A project's settings, rules for agents with their references, and pauses
-- move to its repositories (#326; docs/design/workspace/README.md, "Moving
-- today's data across", steps 2, 3, 6 and 7). After it a project keeps
-- only its name and its repositories.
--
-- Step 2 (defaults where a workspace's code accounts disagree) has nothing
-- left to move: settings at an organization have been kept once for each
-- workspace, under its ID, since migration 0158, and a code account joins
-- a workspace only while its own workspace holds no values, so a
-- workspace's code accounts can't disagree.
--
-- Step 3. Each value a project sets (its own value, its lock or both)
-- becomes the value the workspace set on each of the project's
-- repositories now (level_settings.workspace_value and workspace_lock,
-- migration 0198): a locked one is "Set by the workspace", an only-stricter
-- one "Set by the workspace, may be made stricter", an open one the
-- repository's default. The repository's own value and lock stay as they
-- are, and internal/levels resolves the workspace's values in the place the
-- project's sat, so every repository resolves exactly as before.
-- workspace_from keeps the project a value was copied from: rules for
-- agents and references are still named after it (agentrules.Project), so
-- their principles keep their ids (project:pN), a waiver or an override of
-- one still matches, and the references they name are still found in
-- agent_references at the project's key, where they stay (one copy for all
-- of its repositories, pins and text kept). They are not written into the
-- repository's own list, so its limits (10 references, 10 rules, 4,000
-- characters) don't change.
--
-- Pauses. An open project pause becomes the same pause on each of its
-- repositories, from the same time; so does every past one, so merge time
-- leaves out the same hours as before. level_pause_periods now takes
-- repositories and no project: a repository's period follows the pause the
-- workspace set on it (workspace_value of starts_paused), as an
-- organization's follows its own value.
--
-- Step 6. Each copied value writes one history entry on its repository
-- ("Copied from project Mobile app when projects became groups") and each
-- moved project value one on the project; every changed repository's open
-- pull requests are checked again (level_rechecks), and the settings
-- version moves on so every server copy reads again.
--
-- Step 7. One transaction, safe to run again: a second run finds no
-- project value or project pause left and changes nothing. If it fails,
-- nothing of it stays and the server doesn't start, as for any migration.

ALTER TABLE level_settings ADD COLUMN IF NOT EXISTS workspace_from text NOT NULL DEFAULT '';

-- A repository's pause periods follow the pause the workspace set on it.
CREATE OR REPLACE FUNCTION level_pause_periods_note() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    was boolean := false;
    now_paused boolean := false;
    kind text;
    key text;
BEGIN
    IF TG_OP <> 'INSERT' THEN
        was := OLD.setting = 'starts_paused' AND (
            (OLD.level_kind = 'org' AND coalesce(OLD.value = 'true'::jsonb, false))
            OR (OLD.level_kind = 'repo' AND coalesce(OLD.workspace_value = 'true'::jsonb, false)));
        kind := OLD.level_kind;
        key := OLD.level_key;
    END IF;
    IF TG_OP <> 'DELETE' THEN
        now_paused := NEW.setting = 'starts_paused' AND (
            (NEW.level_kind = 'org' AND coalesce(NEW.value = 'true'::jsonb, false))
            OR (NEW.level_kind = 'repo' AND coalesce(NEW.workspace_value = 'true'::jsonb, false)));
    END IF;
    -- A row moved to another key ends the old key's period and starts the
    -- new key's.
    IF was AND (NOT now_paused OR NEW.level_kind <> kind OR NEW.level_key <> key) THEN
        UPDATE level_pause_periods SET to_at = greatest(now(), from_at)
            WHERE level_kind = kind AND level_key = key AND to_at IS NULL;
    END IF;
    IF now_paused AND NOT (was AND NEW.level_kind = kind AND NEW.level_key = key) THEN
        INSERT INTO level_pause_periods (level_kind, level_key, from_at)
            VALUES (NEW.level_kind, NEW.level_key, now()) ON CONFLICT DO NOTHING;
    END IF;
    RETURN NULL;
END $$;

ALTER TABLE level_pause_periods DROP CONSTRAINT IF EXISTS level_pause_periods_level_kind_check;
ALTER TABLE level_pause_periods DROP CONSTRAINT IF EXISTS level_pause_periods_level;
ALTER TABLE level_pause_periods ADD CONSTRAINT level_pause_periods_level CHECK (level_kind IN ('org', 'project', 'repo'));

DO $$
DECLARE
    v bigint;
BEGIN
    IF to_regclass('projects') IS NULL OR to_regclass('project_repos') IS NULL THEN
        RETURN;
    END IF;

    -- Pauses: each project period, open or past, on each of its
    -- repositories now, before the copied pauses below would open one
    -- from now.
    INSERT INTO level_pause_periods (level_kind, level_key, from_at, to_at)
    SELECT 'repo', r.host || ':' || r.repo_id, pp.from_at, pp.to_at
    FROM level_pause_periods pp JOIN project_repos r ON r.project_id::text = lower(pp.level_key)
    WHERE pp.level_kind = 'project'
    ON CONFLICT DO NOTHING;

    -- Every project value, of a live project or one that is gone.
    DROP TABLE IF EXISTS settings_moving;
    CREATE TEMPORARY TABLE settings_moving ON COMMIT DROP AS
    SELECT ls.level_key AS key, lower(ls.level_key) AS project_id, ls.setting, ls.value, ls.lock, ls.version,
        p.id IS NOT NULL AS live, coalesce(p.name, d.name, '') AS name, p.owner_id,
        (SELECT count(*) FROM project_repos r WHERE r.project_id = p.id) AS repos
    FROM level_settings ls
    LEFT JOIN projects p ON p.id::text = lower(ls.level_key)
    LEFT JOIN deleted_projects d ON d.id::text = lower(ls.level_key)
    WHERE ls.level_kind = 'project';

    -- Step 3: onto each repository, next to its own value.
    DROP TABLE IF EXISTS settings_copied;
    CREATE TEMPORARY TABLE settings_copied (
        level_key text, setting text, version bigint, value jsonb, lock text, repo_name text,
        project_id text, name text, ws_lock text
    ) ON COMMIT DROP;

    WITH up AS (
        INSERT INTO level_settings (level_kind, level_key, setting, value, lock, version, updated_by_id, updated_by_login,
            owner_id, repo_name, workspace_set_by, workspace_value, workspace_lock, workspace_from)
        SELECT 'repo', r.host || ':' || r.repo_id, m.setting, NULL, 'open', 1, 'mergepace:server', 'server',
            m.owner_id, r.repo_name, 'workspace', m.value, m.lock, m.project_id
        FROM settings_moving m JOIN project_repos r ON r.project_id::text = m.project_id
        WHERE m.live AND (m.value IS NOT NULL OR m.lock <> 'open')
        ON CONFLICT (level_kind, level_key, setting) DO UPDATE SET
            workspace_set_by = EXCLUDED.workspace_set_by, workspace_value = EXCLUDED.workspace_value,
            workspace_lock = EXCLUDED.workspace_lock, workspace_from = EXCLUDED.workspace_from,
            version = level_settings.version + 1, updated_at = now()
        RETURNING level_key, setting, version, value, lock, repo_name, workspace_from, workspace_lock
    )
    INSERT INTO settings_copied (level_key, setting, version, value, lock, repo_name, project_id, ws_lock, name)
    SELECT up.level_key, up.setting, up.version, up.value, up.lock, up.repo_name, up.workspace_from, up.workspace_lock,
        coalesce((SELECT p.name FROM projects p WHERE p.id::text = up.workspace_from), '')
    FROM up;

    -- Step 6: one history entry for each copied value, on its repository.
    INSERT INTO level_settings_history (level_kind, level_key, setting, version, value_before, lock_before, by_id, by_login, summary)
    SELECT 'repo', c.level_key, c.setting, c.version, c.value, c.lock, 'mergepace:server', 'server',
        'Copied from project ' || c.name || ' when projects became groups' ||
        CASE c.ws_lock
            WHEN 'locked' THEN ': set by the workspace.'
            WHEN 'stricter' THEN ': set by the workspace, may be made stricter.'
            ELSE ': the repository''s default, which it may change.' END
    FROM settings_copied c
    ON CONFLICT DO NOTHING;

    -- And one for each project value, on the project, which then holds none.
    INSERT INTO level_settings_history (level_kind, level_key, setting, version, value_before, lock_before, by_id, by_login, summary)
    SELECT 'project', m.key, m.setting, m.version + 1, m.value, m.lock, 'mergepace:server', 'server',
        CASE WHEN m.live AND m.repos > 0 AND (m.value IS NOT NULL OR m.lock <> 'open')
            THEN 'Copied to each of the project''s ' || m.repos ||
                CASE WHEN m.repos = 1 THEN ' repository' ELSE ' repositories' END || ' when projects became groups'
            ELSE 'Removed when projects became groups: projects no longer hold settings' END
    FROM settings_moving m
    ON CONFLICT DO NOTHING;

    INSERT INTO audit (by_id, by_login, level_kind, level_key, level_name, what, summary)
    SELECT 'mergepace:server', 'server', 'project', g.project_id, g.name, 'settings moved',
        'Copied ' || g.n || CASE WHEN g.n = 1 THEN ' setting' ELSE ' settings' END || ' to the project''s ' || g.repos ||
        CASE WHEN g.repos = 1 THEN ' repository' ELSE ' repositories' END ||
        ' when projects became groups: each is now set by the workspace there, with the project''s lock.'
    FROM (SELECT m.project_id, max(m.name) AS name, max(m.repos) AS repos, count(*) AS n FROM settings_moving m
        WHERE m.live AND m.repos > 0 AND (m.value IS NOT NULL OR m.lock <> 'open') GROUP BY m.project_id) g;

    DELETE FROM level_settings ls USING settings_moving m WHERE ls.level_kind = 'project' AND ls.level_key = m.key;
    DELETE FROM level_pause_periods WHERE level_kind = 'project';

    -- Every copy reads again, and each changed repository's open pull
    -- requests are checked again.
    IF EXISTS (SELECT 1 FROM settings_moving) THEN
        UPDATE settings_version SET version = version + 1 RETURNING version INTO v;
        INSERT INTO level_rechecks (level_kind, level_key, name, version)
        SELECT DISTINCT ON (c.level_key) 'repo', c.level_key, c.repo_name, v FROM settings_copied c
        ON CONFLICT (level_kind, level_key) DO UPDATE SET version = GREATEST(level_rechecks.version, EXCLUDED.version),
            name = EXCLUDED.name, queued_at = now(), taken_until = NULL;
    END IF;
END $$;

-- A project holds no pause any more.
DELETE FROM level_pause_periods WHERE level_kind = 'project';
ALTER TABLE level_pause_periods DROP CONSTRAINT IF EXISTS level_pause_periods_level;
ALTER TABLE level_pause_periods ADD CONSTRAINT level_pause_periods_level CHECK (level_kind IN ('org', 'repo'));

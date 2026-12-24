-- A project's launchers and connections move to its repositories (#806;
-- docs/design/workspace/README.md, "Moving today's data across", step 3:
-- "Project launchers, connections and references move to each of its
-- repositories (one record shared by them, secrets not unsealed)").
--
-- launcher_repos is which repositories a shared launcher serves
-- (launchers.level_kind 'shared'), by their stable IDs. A project's
-- launcher stays one row with its ID, so its secret (the connection bound
-- to its ID), its paused and broken state, its starts and every "Pause
-- here" stay as they are; only its level changes: level_kind 'shared' and
-- level_key its organization's key (host:owner_id), as an organization's
-- launcher has, so it is sealed, renamed, uninstalled and deleted with its
-- organization. It serves the repositories its project held at the move;
-- a repository added to the project later gets none, and removing it from
-- one repository leaves the others (store.DB.RemoveSharedLauncher).
--
-- connection_repos is the same for a project's connections
-- (connections.level 'shared', level_id the project's ID as before, so the
-- sealed bytes stay bound to the same ID and nothing is opened again).
--
-- A project's lock on the launcher list (level_settings, setting
-- 'launchers') moves to each of its repositories as that repository's own
-- 'launchers' row, with the same lock: its own launchers still don't serve
-- it while the lock is on (store.DB.LaunchersInForce), so nothing gets
-- looser.
--
-- What moves, in this one transaction, safe to run again (a second run
-- finds no project launcher, connection or lock left):
--   1. each launcher at a live project becomes a shared one for the
--      project's repositories now;
--   2. a launcher of a project deleted before (kept paused and without its
--      secret for "Undo the delete") is removed: it served no repository,
--      and a project takes no launcher any more;
--   3. each connection at a project becomes a shared one for its
--      repositories (one of a deleted project for none);
--   4. each project lock on the launcher list goes to its repositories,
--      and the project's row is removed;
--   5. every moved value writes one history entry on its project, and the
--      settings version moves on, so every copy reads again.
CREATE TABLE IF NOT EXISTS launcher_repos (
    launcher_id text NOT NULL REFERENCES launchers (id) ON DELETE CASCADE,
    host        text NOT NULL,
    repo_id     text NOT NULL,
    repo_name   text NOT NULL DEFAULT '',
    PRIMARY KEY (launcher_id, host, repo_id)
);
CREATE INDEX IF NOT EXISTS launcher_repos_repo ON launcher_repos (host, repo_id);

CREATE TABLE IF NOT EXISTS connection_repos (
    connection_id text NOT NULL REFERENCES connections (id) ON DELETE CASCADE,
    host          text NOT NULL,
    repo_id       text NOT NULL,
    repo_name     text NOT NULL DEFAULT '',
    PRIMARY KEY (connection_id, host, repo_id)
);
CREATE INDEX IF NOT EXISTS connection_repos_repo ON connection_repos (host, repo_id);

DO $$
BEGIN
    IF to_regclass('projects') IS NULL OR to_regclass('project_repos') IS NULL THEN
        RETURN;
    END IF;

    -- 1. Launchers at a live project.
    DROP TABLE IF EXISTS launchers_moving;
    CREATE TEMPORARY TABLE launchers_moving ON COMMIT DROP AS
    SELECT l.id, l.kind, p.id AS project_id, p.name, p.host || ':' || p.owner_id AS org_key,
        (SELECT count(*) FROM project_repos r WHERE r.project_id = p.id) AS repos
    FROM launchers l JOIN projects p ON p.id::text = lower(l.level_key)
    WHERE l.level_kind = 'project';

    INSERT INTO launcher_repos (launcher_id, host, repo_id, repo_name)
    SELECT m.id, r.host, r.repo_id, r.repo_name
    FROM launchers_moving m JOIN project_repos r ON r.project_id = m.project_id
    ON CONFLICT DO NOTHING;

    UPDATE launchers l SET level_kind = 'shared', level_key = m.org_key
    FROM launchers_moving m WHERE l.id = m.id;

    INSERT INTO audit (by_id, by_login, level_kind, level_key, level_name, what, summary)
    SELECT 'mergepace:server', 'server', 'project', m.project_id::text, m.name, 'launcher moved',
        'Moved the connection ' || m.id || ' to the project''s ' || m.repos ||
        CASE WHEN m.repos = 1 THEN ' repository' ELSE ' repositories' END ||
        ' when projects became groups: one connection shared by them, its secret kept as it was.'
    FROM launchers_moving m;

    -- 2. Launchers of a project that is gone.
    INSERT INTO audit (by_id, by_login, level_kind, level_key, level_name, what, summary)
    SELECT 'mergepace:server', 'server', 'project', lower(l.level_key), coalesce(d.name, ''), 'launcher removed',
        'Removed the connection ' || l.id || ' of this deleted project when projects became groups: it started agents for no repository.'
    FROM launchers l LEFT JOIN deleted_projects d ON d.id::text = lower(l.level_key)
    WHERE l.level_kind = 'project';
    DELETE FROM launchers WHERE level_kind = 'project';

    -- 3. Connections at a project.
    DROP TABLE IF EXISTS connections_moving;
    CREATE TEMPORARY TABLE connections_moving ON COMMIT DROP AS
    SELECT c.id, c.integration, lower(c.level_id) AS project_id, coalesce(p.name, d.name, '') AS name,
        (SELECT count(*) FROM project_repos r WHERE r.project_id::text = lower(c.level_id)) AS repos
    FROM connections c
    LEFT JOIN projects p ON p.id::text = lower(c.level_id)
    LEFT JOIN deleted_projects d ON d.id::text = lower(c.level_id)
    WHERE c.level = 'project';

    INSERT INTO connection_repos (connection_id, host, repo_id, repo_name)
    SELECT m.id, r.host, r.repo_id, r.repo_name
    FROM connections_moving m JOIN project_repos r ON r.project_id::text = m.project_id
    ON CONFLICT DO NOTHING;

    UPDATE connections c SET level = 'shared' FROM connections_moving m WHERE c.id = m.id;

    INSERT INTO audit (by_id, by_login, level_kind, level_key, level_name, what, summary)
    SELECT 'mergepace:server', 'server', 'project', m.project_id, m.name, 'connection moved',
        'Moved the ' || m.integration || ' integration to the project''s ' || m.repos ||
        CASE WHEN m.repos = 1 THEN ' repository' ELSE ' repositories' END ||
        ' when projects became groups: one integration shared by them, its secrets kept as they were.'
    FROM connections_moving m;

    -- 4. A project's lock on the launcher list.
    DROP TABLE IF EXISTS launcher_locks_moving;
    CREATE TEMPORARY TABLE launcher_locks_moving ON COMMIT DROP AS
    SELECT ls.level_key AS project_id, ls.lock, ls.version, coalesce(p.name, '') AS name, p.id AS live_id, p.owner_id
    FROM level_settings ls LEFT JOIN projects p ON p.id::text = lower(ls.level_key)
    WHERE ls.level_kind = 'project' AND ls.setting = 'launchers';

    INSERT INTO level_settings (level_kind, level_key, setting, value, lock, version, updated_by_id, updated_by_login, owner_id, repo_name)
    SELECT 'repo', r.host || ':' || r.repo_id, 'launchers', NULL, m.lock, 1, 'mergepace:server', 'server', m.owner_id, r.repo_name
    FROM launcher_locks_moving m JOIN project_repos r ON r.project_id = m.live_id
    WHERE m.lock <> 'open'
    ON CONFLICT (level_kind, level_key, setting) DO UPDATE SET
        lock = CASE WHEN level_settings.lock <> 'open' THEN level_settings.lock ELSE EXCLUDED.lock END,
        version = level_settings.version + 1, updated_at = now();

    INSERT INTO level_settings_history (level_kind, level_key, setting, version, value_before, lock_before, by_id, by_login, summary)
    SELECT 'project', m.project_id, 'launchers', m.version + 1, NULL, m.lock, 'mergepace:server', 'server',
        CASE WHEN m.lock <> 'open' AND m.live_id IS NOT NULL
            THEN 'Moved to each of the project''s repositories with its connections when projects became groups'
            ELSE 'Removed when projects became groups: projects no longer hold settings' END
    FROM launcher_locks_moving m
    ON CONFLICT DO NOTHING;

    DELETE FROM level_settings ls USING launcher_locks_moving m
    WHERE ls.level_kind = 'project' AND ls.setting = 'launchers' AND ls.level_key = m.project_id;

    -- 5. Every copy reads the launchers and settings again.
    UPDATE settings_version SET version = version + 1
    WHERE EXISTS (SELECT 1 FROM launchers_moving) OR EXISTS (SELECT 1 FROM connections_moving)
        OR EXISTS (SELECT 1 FROM launcher_locks_moving);
END $$;

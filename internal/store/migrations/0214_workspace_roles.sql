-- Roles and invites given on a project become workspace roles, at most
-- Member (#808; docs/design/workspace/README.md, "Moving today's data
-- across", step 4: "Roles given only on a project are capped at Member
-- (project Admins and Members become Members; Viewers stay Viewers);
-- invites and group grants from company sign-in follow the same rule").
--
-- A role at a project's workspace is a grant at level 'org' under the
-- project's code account key (host:owner_id): the key the People tab of
-- that account lists, and one that counts on every repository of the
-- workspace (store.DB.AccountGrants reads every key of a workspace). The
-- cap: viewer stays viewer; member, admin and owner become member; a role
-- Mergepace doesn't know becomes viewer (it gave nothing, so it never
-- gives more than seeing).
--
-- What moves, in this one transaction, safe to run again (a second run
-- finds no project grant or invite left):
--   1. each grant at a live project, for an account or a company sign-in
--      group, becomes the capped role at the project's workspace. Someone
--      with that role or a higher one on the workspace already (under any
--      of its keys) keeps theirs; one with a lower one there gets the
--      capped role. Several projects of one workspace give the highest
--      capped role once;
--   2. a grant at a project that is gone (deleted before) is removed: it
--      showed no repository;
--   3. each invite of a live project moves to its workspace with the
--      capped role, open or not (so a used link still says it was used).
--      An emailed invite's address stays sealed as it was: address_seal
--      keeps what it was sealed for (store.Invite.AddressSealID). An
--      invite of a project that is gone is removed;
--   4. every moved or removed grant and open invite writes one history
--      entry on its project;
--   5. workspace_roles_moved keeps, for each workspace whose people
--      changed, how many now see every project (they had no role on the
--      workspace) and how many had a project Admin or Owner role that is
--      now lower: Owners see it once on People (workspace_roles_moved_seen
--      keeps who saw it);
--   6. grants and invites take level 'org' only, so a project takes no
--      new role or invite.
ALTER TABLE invites ADD COLUMN IF NOT EXISTS address_seal text NOT NULL DEFAULT '';

CREATE TABLE IF NOT EXISTS workspace_roles_moved (
    key       text        PRIMARY KEY,
    sees_more integer     NOT NULL CHECK (sees_more >= 0),
    capped    integer     NOT NULL CHECK (capped >= 0),
    at        timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS workspace_roles_moved_seen (
    key     text        NOT NULL REFERENCES workspace_roles_moved (key) ON DELETE CASCADE,
    account bigint      NOT NULL,
    at      timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (key, account)
);

DO $$
BEGIN
    IF to_regclass('projects') IS NULL OR to_regclass('workspace_sources') IS NULL THEN
        -- Only a test that runs the migrations out of order gets here: with
        -- no projects, a project's grant or invite showed nothing.
        DELETE FROM grants WHERE level = 'project';
        DELETE FROM invites WHERE level = 'project';
        RETURN;
    END IF;

    -- 1 and 2. Each project grant: its project (live or gone), its
    -- workspace and the role it becomes there.
    DROP TABLE IF EXISTS roles_moving;
    CREATE TEMPORARY TABLE roles_moving ON COMMIT DROP AS
    SELECT g.level_id AS project_id, g.grantee_kind, g.grantee, g.code_host, g.code_host_user_id,
        g.provider_config, g.tenant, g.role, g.by, g.by_login, g.at,
        p.id IS NOT NULL AS live, coalesce(p.name, d.name, '') AS name,
        p.host || ':' || p.owner_id AS target,
        coalesce(p.org_id, s.org_id)::text AS workspace,
        CASE WHEN g.role IN ('member', 'admin', 'owner') THEN 'member' ELSE 'viewer' END AS capped,
        coalesce(array_position(ARRAY['viewer', 'member', 'admin', 'owner'], g.role), 0) AS was,
        CASE WHEN g.grantee_kind = 'group' THEN 'group ' || g.grantee
            ELSE coalesce(nullif(a.display_name, ''), 'account ' || g.grantee) END AS who
    FROM grants g
    LEFT JOIN projects p ON p.id::text = lower(g.level_id)
    LEFT JOIN deleted_projects d ON d.id::text = lower(g.level_id)
    LEFT JOIN workspace_sources s ON s.host = p.host AND s.owner_id = p.owner_id
    LEFT JOIN accounts a ON g.grantee_kind = 'account' AND a.id::text = g.grantee
    WHERE g.level = 'project';

    -- had: the highest role the grantee has on the workspace now, under
    -- any of its keys (0 for none, or only one Mergepace doesn't know).
    ALTER TABLE roles_moving ADD COLUMN had integer NOT NULL DEFAULT 0;
    UPDATE roles_moving m SET had = coalesce((SELECT max(coalesce(array_position(ARRAY['viewer', 'member', 'admin', 'owner'], g.role), 0))
        FROM grants g WHERE g.level = 'org' AND g.grantee_kind = m.grantee_kind AND g.grantee = m.grantee
            AND (g.level_id = m.target OR (m.workspace IS NOT NULL AND (lower(g.level_id) = m.workspace
                OR g.level_id IN (SELECT w.host || ':' || w.owner_id FROM workspace_sources w WHERE w.org_id::text = m.workspace))))), 0)
    WHERE m.live;

    -- One grant per workspace key and grantee: the highest capped role.
    INSERT INTO grants (level, level_id, grantee_kind, grantee, code_host, code_host_user_id, provider_config, tenant, role, by, by_login, at)
    SELECT DISTINCT ON (m.target, m.grantee_kind, m.grantee)
        'org', m.target, m.grantee_kind, m.grantee, m.code_host, m.code_host_user_id, m.provider_config, m.tenant,
        m.capped, m.by, m.by_login, m.at
    FROM roles_moving m
    WHERE m.live AND m.had < array_position(ARRAY['viewer', 'member', 'admin', 'owner'], m.capped)
    ORDER BY m.target, m.grantee_kind, m.grantee, array_position(ARRAY['viewer', 'member', 'admin', 'owner'], m.capped) DESC, m.at DESC
    ON CONFLICT (level, level_id, grantee_kind, grantee) DO UPDATE SET
        role = EXCLUDED.role, by = EXCLUDED.by, by_login = EXCLUDED.by_login, at = EXCLUDED.at
    WHERE coalesce(array_position(ARRAY['viewer', 'member', 'admin', 'owner'], grants.role), 0)
        < array_position(ARRAY['viewer', 'member', 'admin', 'owner'], EXCLUDED.role);

    -- 5. What Owners see once, for each workspace (or code account with no
    -- workspace) whose people changed.
    INSERT INTO workspace_roles_moved (key, sees_more, capped)
    SELECT k.key, k.sees_more, k.capped FROM (
        SELECT coalesce(m.workspace, m.target) AS key,
            count(DISTINCT m.grantee_kind || ':' || m.grantee) FILTER (WHERE m.had = 0) AS sees_more,
            count(DISTINCT m.grantee_kind || ':' || m.grantee) FILTER (WHERE m.was > 2 AND m.was > greatest(m.had, 2)) AS capped
        FROM roles_moving m WHERE m.live
        GROUP BY coalesce(m.workspace, m.target)) k
    WHERE k.sees_more > 0 OR k.capped > 0
    ON CONFLICT (key) DO NOTHING;

    -- 4. One history entry for each project grant, then they go.
    INSERT INTO audit (by_id, by_login, level_kind, level_key, level_name, what, summary)
    SELECT 'mergepace:server', 'server', 'project', lower(m.project_id), m.name,
        CASE WHEN m.live THEN 'role moved' ELSE 'role removed' END,
        CASE
            WHEN NOT m.live THEN 'Removed ' || m.who || '''s role on this deleted project when projects became groups: it showed no repository.'
            WHEN m.had >= array_position(ARRAY['viewer', 'member', 'admin', 'owner'], m.capped) THEN
                'Removed ' || m.who || '''s ' || initcap(coalesce(nullif(m.role, ''), 'unknown')) || ' role on this project when projects became groups: they keep the '
                || initcap((ARRAY['viewer', 'member', 'admin', 'owner'])[m.had]) || ' role they have on the workspace.'
            ELSE 'Moved ' || m.who || '''s ' || initcap(coalesce(nullif(m.role, ''), 'unknown')) || ' role on this project to the workspace as '
                || initcap(m.capped) || ' when projects became groups: a role given on a project is at most Member on the workspace.'
        END
    FROM roles_moving m;

    DELETE FROM grants WHERE level = 'project';

    -- 3. Invites.
    DROP TABLE IF EXISTS invites_moving;
    CREATE TEMPORARY TABLE invites_moving ON COMMIT DROP AS
    SELECT i.id, i.level_id AS project_id, i.role, p.id IS NOT NULL AS live, coalesce(p.name, d.name, '') AS name,
        p.host || ':' || p.owner_id AS target,
        CASE WHEN i.role IN ('member', 'admin') THEN 'member' ELSE 'viewer' END AS capped,
        i.used_at IS NULL AND i.withdrawn_at IS NULL AND i.expires > now() AS open
    FROM invites i
    LEFT JOIN projects p ON p.id::text = lower(i.level_id)
    LEFT JOIN deleted_projects d ON d.id::text = lower(i.level_id)
    WHERE i.level = 'project';

    INSERT INTO audit (by_id, by_login, level_kind, level_key, level_name, what, summary)
    SELECT 'mergepace:server', 'server', 'project', lower(m.project_id), m.name,
        CASE WHEN m.live THEN 'invite moved' ELSE 'invite withdrawn' END,
        CASE WHEN m.live THEN 'Moved an open invite link for the ' || initcap(m.role) || ' role to the workspace as '
                || initcap(m.capped) || ' when projects became groups: a role given on a project is at most Member on the workspace.'
            ELSE 'Withdrew an open invite link for the ' || initcap(m.role) || ' role of this deleted project when projects became groups.' END
    FROM invites_moving m WHERE m.open;

    UPDATE invites i SET level = 'org', level_id = m.target, role = m.capped,
        address_seal = CASE WHEN i.address IS NOT NULL AND i.address_seal = '' THEN 'invite-address:project:' || i.level_id ELSE i.address_seal END
    FROM invites_moving m WHERE i.id = m.id AND m.live;

    DELETE FROM invites i USING invites_moving m WHERE i.id = m.id AND NOT m.live;
END $$;

-- 6. A project takes no new role or invite.
ALTER TABLE grants DROP CONSTRAINT IF EXISTS grants_level_check;
ALTER TABLE grants DROP CONSTRAINT IF EXISTS grants_level_org;
ALTER TABLE grants ADD CONSTRAINT grants_level_org CHECK (level = 'org');
ALTER TABLE invites DROP CONSTRAINT IF EXISTS invites_level_check;
ALTER TABLE invites DROP CONSTRAINT IF EXISTS invites_level_org;
ALTER TABLE invites ADD CONSTRAINT invites_level_org CHECK (level = 'org');

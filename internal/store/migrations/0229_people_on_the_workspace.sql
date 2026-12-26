-- Roles, invites and stops of group roles belong to the workspace itself
-- (#1432): kept under its ID, not under the key of the code account they
-- were given through (host:owner_id), so connecting, moving or
-- disconnecting an account changes nobody's role.
--
-- What moves, in this one transaction, safe to run again: every row kept
-- under a connected account's key. A person or group with several keeps the
-- highest role, and a person with several stops the newest. An emailed
-- invite's address stays sealed as it was: address_seal keeps what it was
-- sealed for (store.Invite.AddressSealID). Rows of an account in no
-- workspace stay under its key. A server copy still running the version
-- before this may write under an account's key until it stops: every read
-- finds those too (store.grantLevelKeys), and the next change moves them.
DO $$
BEGIN
    IF to_regclass('workspace_sources') IS NULL THEN
        RETURN; -- only a test that leaves migrations out gets here
    END IF;

    INSERT INTO grants (level, level_id, grantee_kind, grantee, code_host, code_host_user_id, provider_config, tenant, role, by, by_login, at)
    SELECT DISTINCT ON (s.org_id, g.grantee_kind, g.grantee)
        'org', s.org_id::text, g.grantee_kind, g.grantee, g.code_host, g.code_host_user_id, g.provider_config, g.tenant, g.role, g.by, g.by_login, g.at
    FROM grants g JOIN workspace_sources s ON g.level_id = s.host || ':' || s.owner_id
    WHERE g.level = 'org'
    ORDER BY s.org_id, g.grantee_kind, g.grantee, coalesce(array_position(ARRAY['viewer', 'member', 'admin', 'owner'], g.role), 0) DESC, g.at DESC
    ON CONFLICT (level, level_id, grantee_kind, grantee) DO UPDATE SET
        role = EXCLUDED.role, by = EXCLUDED.by, by_login = EXCLUDED.by_login, at = EXCLUDED.at
    WHERE coalesce(array_position(ARRAY['viewer', 'member', 'admin', 'owner'], grants.role), 0)
        < coalesce(array_position(ARRAY['viewer', 'member', 'admin', 'owner'], EXCLUDED.role), 0);
    DELETE FROM grants g USING workspace_sources s WHERE g.level = 'org' AND g.level_id = s.host || ':' || s.owner_id;

    INSERT INTO grant_stops (level, level_id, account_id, by, by_login, at)
    SELECT DISTINCT ON (s.org_id, g.account_id) 'org', s.org_id::text, g.account_id, g.by, g.by_login, g.at
    FROM grant_stops g JOIN workspace_sources s ON g.level_id = s.host || ':' || s.owner_id
    WHERE g.level = 'org'
    ORDER BY s.org_id, g.account_id, g.at DESC
    ON CONFLICT (level, level_id, account_id) DO UPDATE SET by = EXCLUDED.by, by_login = EXCLUDED.by_login, at = EXCLUDED.at
    WHERE grant_stops.at < EXCLUDED.at;
    DELETE FROM grant_stops g USING workspace_sources s WHERE g.level = 'org' AND g.level_id = s.host || ':' || s.owner_id;

    UPDATE invites i SET level_id = s.org_id::text,
        address_seal = CASE WHEN i.address IS NOT NULL AND i.address_seal = '' THEN 'invite-address:org:' || i.level_id ELSE i.address_seal END
    FROM workspace_sources s WHERE i.level = 'org' AND i.level_id = s.host || ':' || s.owner_id;
END $$;

-- The workspace a code account was the only one of when its code host said
-- Mergepace can't reach it any more (the app was removed): installed again,
-- it finds that workspace as it was, its people included. One a person
-- disconnected has no row here.
DO $$
BEGIN
    IF to_regclass('workspaces') IS NULL THEN
        RETURN; -- as above
    END IF;
    CREATE TABLE IF NOT EXISTS workspace_sources_gone (
        host     text        NOT NULL,
        owner_id text        NOT NULL,
        org_id   uuid        NOT NULL REFERENCES workspaces (id) ON DELETE CASCADE,
        at       timestamptz NOT NULL,
        PRIMARY KEY (host, owner_id)
    );
    CREATE INDEX IF NOT EXISTS workspace_sources_gone_org ON workspace_sources_gone (org_id);
END $$;

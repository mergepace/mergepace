-- Who has access to a workspace's repositories from its code hosts, as each
-- host last said it (#1432, internal/hostpeople): for People to show at once.
-- It decides nothing, and it goes with the workspace and when one of its
-- accounts is disconnected. Safe to run again.
DO $$
BEGIN
    IF to_regclass('workspaces') IS NULL THEN
        RETURN; -- only a test that leaves migrations out gets here
    END IF;
    CREATE TABLE IF NOT EXISTS workspace_host_people (
        org_id        uuid        PRIMARY KEY REFERENCES workspaces (id) ON DELETE CASCADE,
        list          jsonb,
        read_at       timestamptz,
        changed_at    timestamptz,
        claimed_until timestamptz
    );
END $$;

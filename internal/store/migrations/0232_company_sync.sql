-- "Keep people in sync" (#1432, internal/scim): a workspace's company sends
-- who works there and in which groups. Off for every workspace until an Owner
-- turns it on, on a server whose operator allows it. Safe to run again.
--
-- company_sync: the key the company's sign-in calls with, as its SHA-256.
-- company_people: each person by the company's own fixed ID (external_id, the
-- subject of their sign-in), never matched by a name or an email. What else is
-- kept is what SCIM must answer again: the user name and the name shown. One
-- the company removed keeps only the ID, off, so they can't sign in again.
-- company_sync_groups: a group and, in group_key, the ID grants name it by.
DO $$
BEGIN
    IF to_regclass('company_signins') IS NULL OR to_regclass('workspaces') IS NULL THEN
        RETURN; -- only a test that leaves migrations out gets here
    END IF;
    CREATE TABLE IF NOT EXISTS company_sync (
        org_id       uuid        PRIMARY KEY REFERENCES company_signins (org_id) ON DELETE CASCADE,
        key_hash     text        NOT NULL UNIQUE,
        tenant       text        NOT NULL,
        set_by       text        NOT NULL,
        set_by_login text        NOT NULL DEFAULT '',
        set_at       timestamptz NOT NULL,
        used_at      timestamptz
    );
    CREATE TABLE IF NOT EXISTS company_people (
        id          uuid        PRIMARY KEY,
        org_id      uuid        NOT NULL REFERENCES company_sync (org_id) ON DELETE CASCADE,
        external_id text        NOT NULL,
        user_name   text,
        name        text        NOT NULL DEFAULT '',
        active      boolean     NOT NULL,
        off_at      timestamptz,
        created     timestamptz NOT NULL,
        updated     timestamptz NOT NULL,
        UNIQUE (org_id, external_id)
    );
    CREATE UNIQUE INDEX IF NOT EXISTS company_people_user_name ON company_people (org_id, lower(user_name));
    CREATE TABLE IF NOT EXISTS company_sync_groups (
        id          uuid        PRIMARY KEY,
        org_id      uuid        NOT NULL REFERENCES company_sync (org_id) ON DELETE CASCADE,
        external_id text        NOT NULL DEFAULT '',
        name        text        NOT NULL,
        group_key   text        NOT NULL,
        created     timestamptz NOT NULL,
        updated     timestamptz NOT NULL,
        UNIQUE (org_id, group_key)
    );
    CREATE UNIQUE INDEX IF NOT EXISTS company_sync_groups_name ON company_sync_groups (org_id, lower(name));
    CREATE TABLE IF NOT EXISTS company_sync_members (
        group_id  uuid NOT NULL REFERENCES company_sync_groups (id) ON DELETE CASCADE,
        person_id uuid NOT NULL REFERENCES company_people (id) ON DELETE CASCADE,
        PRIMARY KEY (group_id, person_id)
    );
    CREATE INDEX IF NOT EXISTS company_sync_members_person ON company_sync_members (person_id);
END $$;

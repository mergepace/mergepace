-- Organizations become workspaces (docs/design/workspace/README.md, "In the
-- code", build step 1; #231): a rename only, no data changes.
--   * orgs (Mergepace's own organization: its UUID, name and slug) is now
--     workspaces;
--   * org_links (a code account connected to at most one of them) is now
--     workspace_sources.
-- Their constraints and indexes follow the tables' new names. The foreign
-- keys other tables hold on them follow the table itself; the columns keep
-- their names (org_id) until the steps that change those tables.
-- org_id_of_login read org_links by name, so it is made again reading
-- workspace_sources (same answer).
-- Code-host owners stay host_owners. Safe to run again: each rename runs
-- only while the old name is there and the new one isn't.

DO $$
BEGIN
    IF to_regclass('workspaces') IS NULL AND to_regclass('orgs') IS NOT NULL THEN
        ALTER TABLE orgs RENAME TO workspaces;
    END IF;
    IF to_regclass('workspace_sources') IS NULL AND to_regclass('org_links') IS NOT NULL THEN
        ALTER TABLE org_links RENAME TO workspace_sources;
    END IF;
    IF EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid = 'workspaces'::regclass AND conname = 'orgs_name_check') THEN
        ALTER TABLE workspaces RENAME CONSTRAINT orgs_name_check TO workspaces_name_check;
    END IF;
    IF EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid = 'workspaces'::regclass AND conname = 'orgs_slug_check') THEN
        ALTER TABLE workspaces RENAME CONSTRAINT orgs_slug_check TO workspaces_slug_check;
    END IF;
    IF EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid = 'workspace_sources'::regclass AND conname = 'org_links_org_id_fkey') THEN
        ALTER TABLE workspace_sources RENAME CONSTRAINT org_links_org_id_fkey TO workspace_sources_org_id_fkey;
    END IF;
END $$;

-- The primary keys' indexes carry their constraints' names with them.
ALTER INDEX IF EXISTS orgs_pkey RENAME TO workspaces_pkey;
ALTER INDEX IF EXISTS orgs_name RENAME TO workspaces_name;
ALTER INDEX IF EXISTS orgs_slug RENAME TO workspaces_slug;
ALTER INDEX IF EXISTS org_links_pkey RENAME TO workspace_sources_pkey;
ALTER INDEX IF EXISTS org_links_org RENAME TO workspace_sources_workspace;
ALTER INDEX IF EXISTS org_links_level_key RENAME TO workspace_sources_level_key;

CREATE OR REPLACE FUNCTION org_id_of_login(login text) RETURNS uuid LANGUAGE sql STABLE AS $f$
    SELECT min(l.org_id::text)::uuid FROM host_owners h
        JOIN workspace_sources l ON l.host = h.host AND l.owner_id = h.owner_id
        WHERE h.owner_login <> '' AND lower(h.owner_login) = lower(login)
        HAVING count(*) = 1
$f$;

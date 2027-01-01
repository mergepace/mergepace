-- The groups a person's company sign-in carried, kept with their account
-- (#1639; decided on #1397, owner, 2026-12-31): a document connection made
-- by signing in stops once that person has no role left in the workspace,
-- and in a workspace that gives a role to a company group, Mergepace can
-- tell from these whether they are still in one. One row per account and
-- workspace, the newest sign-in's (at most access.MaxGroups groups); the
-- next sign-in replaces it. They go with the account, with the workspace's
-- company sign-in (removed, or the workspace deleted) and, when that
-- sign-in changes, by store.DB.SaveCompanySignIn. Nothing shows them.
DO $$
BEGIN
    IF to_regclass('company_signins') IS NULL OR to_regclass('accounts') IS NULL THEN
        RETURN; -- only a test that leaves migrations out gets here
    END IF;
    CREATE TABLE IF NOT EXISTS account_groups (
        account_id      bigint      NOT NULL REFERENCES accounts (id) ON DELETE CASCADE,
        org_id          uuid        NOT NULL REFERENCES company_signins (org_id) ON DELETE CASCADE,
        provider_config text        NOT NULL,
        tenant          text        NOT NULL,
        groups          text[]      NOT NULL DEFAULT '{}',
        signed_in_at    timestamptz NOT NULL,
        PRIMARY KEY (account_id, org_id)
    );
    CREATE INDEX IF NOT EXISTS account_groups_org ON account_groups (org_id);
END $$;

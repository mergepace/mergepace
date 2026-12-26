-- The groups a workspace's company sign-in has told of (#1432), so an Owner
-- picks one to give a role to: its ID as sign-ins carry it, its name when the
-- company said one. Nobody's membership is kept here. They go with the
-- sign-in. Safe to run again.
CREATE TABLE IF NOT EXISTS company_groups (
    provider_config text        NOT NULL,
    tenant          text        NOT NULL,
    group_id        text        NOT NULL,
    name            text        NOT NULL DEFAULT '',
    seen_at         timestamptz NOT NULL,
    PRIMARY KEY (provider_config, tenant, group_id)
);
DO $$
BEGIN
    IF to_regclass('company_signins') IS NOT NULL AND NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conname = 'company_groups_provider_fkey') THEN
        ALTER TABLE company_groups ADD CONSTRAINT company_groups_provider_fkey
            FOREIGN KEY (provider_config) REFERENCES company_signins (provider_config) ON DELETE CASCADE ON UPDATE CASCADE;
    END IF;
END $$;

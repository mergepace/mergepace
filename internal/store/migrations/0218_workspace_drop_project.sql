-- Projects hold no settings any more: the project kind leaves every level
-- table (#327; docs/design/workspace/README.md, "In the code": "Every
-- level_kind check, grants, invites, level_rechecks, level_pause_periods
-- and usage_buckets lose project in the same migration").
--
-- Migrations 0212 (budgets), 0213 (launchers and connections), 0214
-- (roles and invites) and 0216 (settings, rules for agents and pauses)
-- moved every project value onto its repositories or its workspace. This
-- one first checks that nothing is left: when a project value is still
-- unmoved it refuses, says which table holds how many, and changes
-- nothing, so the server doesn't start and no value is dropped silently.
-- Then each table's check takes the project kind out, so no project value
-- can be written again.
--
-- What stays: a project's history (level_settings_history and audit
-- entries at level_kind 'project') stays readable, and so do the rules for
-- agents and references copied from a project (level_settings.
-- workspace_from, agent_references at level 'project'): they are named
-- after the project they came from, not settings at it.
--
-- Usage buckets at a project are deleted, not checked: 0212 moved the
-- buckets of every project that still had a budget onto `shared`, so the
-- period's spend of every moved budget is counted there. The project
-- buckets still left belong to a project whose budget was removed (removing
-- a budget doesn't rebuild its buckets) or to a project deleted (deleting a
-- project leaves its buckets until the prune) before 0212 ran. No budget
-- counts them, before this migration or after it, so they are no unmoved
-- value, and refusing on them would stop the server until the prune caught
-- up, up to 8 days later.
--
-- One transaction, safe to run again: a second run finds nothing left and
-- the checks already there. When it refuses, the deleted buckets come back
-- with the rest.
DELETE FROM usage_buckets WHERE level_kind = 'project';

DO $$
DECLARE
    left_over text := '';
    n bigint;
BEGIN
    SELECT count(*) INTO n FROM level_settings WHERE level_kind = 'project';
    IF n > 0 THEN left_over := left_over || format(', %s in level_settings', n); END IF;
    SELECT count(*) INTO n FROM launchers WHERE level_kind = 'project';
    IF n > 0 THEN left_over := left_over || format(', %s in launchers', n); END IF;
    SELECT count(*) INTO n FROM connections WHERE level = 'project';
    IF n > 0 THEN left_over := left_over || format(', %s in connections', n); END IF;
    SELECT count(*) INTO n FROM grants WHERE level = 'project';
    IF n > 0 THEN left_over := left_over || format(', %s in grants', n); END IF;
    SELECT count(*) INTO n FROM invites WHERE level = 'project';
    IF n > 0 THEN left_over := left_over || format(', %s in invites', n); END IF;
    SELECT count(*) INTO n FROM level_pause_periods WHERE level_kind = 'project';
    IF n > 0 THEN left_over := left_over || format(', %s in level_pause_periods', n); END IF;
    SELECT count(*) INTO n FROM level_rechecks WHERE level_kind = 'project';
    IF n > 0 THEN left_over := left_over || format(', %s in level_rechecks', n); END IF;
    IF left_over <> '' THEN
        RAISE EXCEPTION 'Projects still hold values that were not moved to their repositories or workspace: %. Nothing was changed. Run the earlier migrations (0212 to 0216) again, or move these rows by hand, then start the server again.',
            substr(left_over, 3);
    END IF;
END $$;

ALTER TABLE level_settings DROP CONSTRAINT IF EXISTS level_settings_level_kind_check;
ALTER TABLE level_settings DROP CONSTRAINT IF EXISTS level_settings_level;
ALTER TABLE level_settings ADD CONSTRAINT level_settings_level CHECK (level_kind IN ('org', 'repo'));

ALTER TABLE usage_buckets DROP CONSTRAINT IF EXISTS usage_buckets_no_project;
ALTER TABLE usage_buckets ADD CONSTRAINT usage_buckets_no_project CHECK (level_kind <> 'project');

ALTER TABLE launchers DROP CONSTRAINT IF EXISTS launchers_no_project;
ALTER TABLE launchers ADD CONSTRAINT launchers_no_project CHECK (level_kind <> 'project');

ALTER TABLE connections DROP CONSTRAINT IF EXISTS connections_no_project;
ALTER TABLE connections ADD CONSTRAINT connections_no_project CHECK (level <> 'project');

-- grants, invites (0214), level_pause_periods (0216) and level_rechecks
-- (0093) already take no project: their checks stay as they are. Their
-- leftover counts above can find nothing; they are only a backstop.

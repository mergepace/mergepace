-- A connection's size (its launcher's tier) is read from the model in its
-- newest usage report while nobody picked one (#21; docs/design/simple,
-- "Agents and tokens"). A size a person picked is never changed.

-- Whether a person picked the launcher's tier. The tier column is saved as
-- 'standard' when none was given, so a saved 'standard' can't be told from
-- a picked one at insert: only another tier counts as picked there, and
-- every later change of the tier (Team › Change) counts as picked. Saving
-- the same tier again (a change of roles only) picks nothing.
ALTER TABLE launchers ADD COLUMN IF NOT EXISTS tier_picked boolean NOT NULL DEFAULT false;
UPDATE launchers SET tier_picked = true WHERE tier <> 'standard' AND NOT tier_picked;

CREATE OR REPLACE FUNCTION launchers_tier_picked() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'INSERT' THEN
        NEW.tier_picked := NEW.tier_picked OR NEW.tier <> 'standard';
    ELSIF NEW.tier IS DISTINCT FROM OLD.tier THEN
        NEW.tier_picked := true;
    ELSE
        NEW.tier_picked := NEW.tier_picked OR OLD.tier_picked;
    END IF;
    RETURN NEW;
END $$;

CREATE OR REPLACE TRIGGER launchers_tier_picked BEFORE INSERT OR UPDATE ON launchers
    FOR EACH ROW EXECUTE FUNCTION launchers_tier_picked();

-- The size read for each launcher. tier is '' for a model no agent adapter
-- knows (counts as standard). No foreign key, so a report racing a removal
-- doesn't fail; TiersRead reads only launchers that exist.
CREATE TABLE IF NOT EXISTS launcher_tier_reads (
    launcher_id text PRIMARY KEY,
    tier        text NOT NULL DEFAULT '',
    model       text NOT NULL DEFAULT '',
    read_at     timestamptz NOT NULL       -- when the report it came from was received
);

-- "Small tasks could run on a lighter model" dismissed on a repository's
-- Team page: hidden until until_at (30 days after).
CREATE TABLE IF NOT EXISTS tier_suggestion_dismissed (
    repo        text PRIMARY KEY,           -- lower(repo)
    until_at    timestamptz NOT NULL,
    by_login    text NOT NULL DEFAULT ''
);

-- Team › Change › Tier › Automatic (#1362): a connection whose size a
-- person picked can go back to having it read from its runs. The update
-- that does it sets the tier back to 'standard' with tier_picked off; the
-- trigger from migration 0222 set tier_picked on any tier change and never
-- cleared it. Any other change of the tier still counts as picked, and
-- saving the same tier again (a change of roles only) keeps the flag as it
-- was. A launcher saved with no tier ('') that is set to 'standard' with
-- the flag off was never picked, so it stays unpicked too.
CREATE OR REPLACE FUNCTION launchers_tier_picked() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'INSERT' THEN
        NEW.tier_picked := NEW.tier_picked OR NEW.tier <> 'standard';
    ELSIF NEW.tier = 'standard' AND NOT NEW.tier_picked AND (OLD.tier_picked OR OLD.tier = '') THEN
        NEW.tier_picked := false;
    ELSIF NEW.tier IS DISTINCT FROM OLD.tier THEN
        NEW.tier_picked := true;
    ELSE
        NEW.tier_picked := NEW.tier_picked OR OLD.tier_picked;
    END IF;
    RETURN NEW;
END $$;

-- What an account's rows are kept under follows the account, not its name.
-- org_plans, workspace_plans, org_month_merges, org_month_merge_counts,
-- org_cap_grace, org_keys, connection_log, connection_log_counts and
-- recovery_counts (its checks) keep a code account by its lower-case login,
-- and a login can change and then be another account's. host_owners knows
-- which account (code host and stable ID) has a login, so a change there
-- now moves those rows in the same transaction:
--   * an account renamed takes its rows to its new login;
--   * an account seen with a login another account of the same host still
--     has (that one's rename never reached Mergepace) gets none of its
--     rows: they wait under account_ref, its host and ID (rows_aside),
--     until its new login is seen or it is the only one with this one.
-- No login starts with "-", so account_ref is never one. It must stay the
-- same text as plans.AccountRef. Safe to run again.
ALTER TABLE host_owners ADD COLUMN IF NOT EXISTS rows_aside boolean NOT NULL DEFAULT false;

CREATE OR REPLACE FUNCTION account_ref(host text, owner_id text) RETURNS text LANGUAGE sql IMMUTABLE AS $f$
    SELECT '-id:' || lower(host) || ':' || lower(owner_id)
$f$;

-- move_account_rows moves every row kept under was to now. Rows already
-- under now were saved for a login no known account had: the account's own
-- win. A sealing key there may still open secrets, so it is kept, detached
-- ("-moved:", store/orgkeys.go), until nothing is sealed with it.
CREATE OR REPLACE FUNCTION move_account_rows(was text, now_ text) RETURNS void LANGUAGE plpgsql AS $f$
DECLARE
    key_id text;
    key_org uuid;
BEGIN
    IF was = now_ THEN
        RETURN;
    END IF;
    IF EXISTS (SELECT 1 FROM org_plans WHERE org = was) THEN
        DELETE FROM org_plans WHERE org = now_;
        UPDATE org_plans SET org = now_ WHERE org = was;
    END IF;
    UPDATE workspace_plans SET org = now_ WHERE org = was;

    IF EXISTS (SELECT 1 FROM org_month_merge_counts WHERE org = was) THEN
        DELETE FROM org_month_merges WHERE org = now_;
        DELETE FROM org_month_merge_counts WHERE org = now_;
        -- The repository's name starts with the login too, so a merge saved
        -- again under the new name still counts once.
        UPDATE org_month_merges SET org = now_, repo = now_ || '/' || split_part(repo, '/', 2) WHERE org = was;
        UPDATE org_month_merge_counts SET org = now_ WHERE org = was;
    END IF;
    IF EXISTS (SELECT 1 FROM org_cap_grace WHERE org = was) THEN
        DELETE FROM org_cap_grace WHERE org = now_;
        UPDATE org_cap_grace SET org = now_ WHERE org = was;
    END IF;

    SELECT id, org_id INTO key_id, key_org FROM org_keys WHERE org = was;
    IF FOUND THEN
        UPDATE org_keys SET org = '-moved:' || id WHERE org = now_;
        UPDATE org_keys SET org = now_ WHERE id = key_id;
        -- Its workspace stays: the trigger on org reads it by login, and an
        -- account whose login isn't known has none to read.
        UPDATE org_keys SET org_id = key_org WHERE id = key_id AND org_id IS NULL;
    END IF;

    UPDATE connection_log SET org = now_ WHERE org = was;
    INSERT INTO connection_log_counts (org, n) SELECT now_, n FROM connection_log_counts WHERE org = was
        ON CONFLICT (org) DO UPDATE SET n = connection_log_counts.n + EXCLUDED.n;
    DELETE FROM connection_log_counts WHERE org = was;

    -- kind:login:connection (askwho.CountKey).
    DELETE FROM recovery_counts k USING recovery_counts o
        WHERE k.kind = 'checks' AND o.kind = 'checks' AND k.period = o.period
            AND starts_with(o.owner, split_part(o.owner, ':', 1) || ':' || was || ':')
            AND k.owner = split_part(o.owner, ':', 1) || ':' || now_ || substr(o.owner, length(split_part(o.owner, ':', 1) || ':' || was) + 1);
    UPDATE recovery_counts o
        SET owner = split_part(o.owner, ':', 1) || ':' || now_ || substr(o.owner, length(split_part(o.owner, ':', 1) || ':' || was) + 1)
        WHERE o.kind = 'checks' AND starts_with(o.owner, split_part(o.owner, ':', 1) || ':' || was || ':');
END
$f$;

CREATE OR REPLACE FUNCTION host_owner_named() RETURNS trigger LANGUAGE plpgsql AS $f$
DECLARE
    was text := '';
    now_ text := lower(NEW.owner_login);
    ref text := account_ref(NEW.host, NEW.owner_id);
    other text;
BEGIN
    IF TG_OP = 'UPDATE' THEN
        was := lower(OLD.owner_login);
    END IF;
    IF was = now_ THEN
        RETURN NULL;
    END IF;
    -- The login's rows are its last holder's: set them aside first.
    FOR other IN UPDATE host_owners SET rows_aside = true
        WHERE now_ <> '' AND host = NEW.host AND owner_id <> NEW.owner_id AND lower(owner_login) = now_ AND NOT rows_aside
        RETURNING owner_id LOOP
        PERFORM move_account_rows(now_, account_ref(NEW.host, other));
    END LOOP;
    -- With no login before, it has no rows of its own yet.
    IF NEW.rows_aside THEN
        PERFORM move_account_rows(ref, CASE WHEN now_ = '' THEN ref ELSE now_ END);
    ELSIF was <> '' THEN
        PERFORM move_account_rows(was, CASE WHEN now_ = '' THEN ref ELSE now_ END);
    END IF;
    UPDATE host_owners SET rows_aside = (now_ = '')
        WHERE host = NEW.host AND owner_id = NEW.owner_id AND rows_aside <> (now_ = '');
    -- The login it left may be one other account's alone now.
    IF was <> '' AND (SELECT count(*) FROM host_owners WHERE host = NEW.host AND lower(owner_login) = was) = 1 THEN
        FOR other IN UPDATE host_owners SET rows_aside = false
            WHERE host = NEW.host AND lower(owner_login) = was AND rows_aside RETURNING owner_id LOOP
            PERFORM move_account_rows(account_ref(NEW.host, other), was);
        END LOOP;
    END IF;
    RETURN NULL;
END
$f$;
CREATE OR REPLACE TRIGGER host_owners_named AFTER INSERT OR UPDATE OF owner_login ON host_owners
    FOR EACH ROW EXECUTE FUNCTION host_owner_named();

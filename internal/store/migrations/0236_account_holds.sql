-- Account holds (#1468; docs/design/resume/README.md, section 5): credits
-- belong to an account, so a run that stopped for credits (its final
-- usage report ended plan_limit) holds every launcher whose runs sign in
-- as that account, in every repository. One row per account, in lower
-- case. repo and start_id are the stop that made the hold: that
-- repository's runs make the tries. tried_at is the latest try (one start
-- that checks whether the credits are back; taken by comparing it, so two
-- server copies never both take one), freed_at when a run of the account
-- started after since called in, and answers the platform's answers to
-- the tries (cleaned: Mergepace's own words with the status, at most 10).
-- launchers are the IDs of the launchers seen running as the account
-- while it is held (at most 100), so they stay held once the starts that
-- showed it are older than a run reads.
-- A save deletes rows freed more than 7 days before.
CREATE TABLE IF NOT EXISTS account_holds (
    account   text        PRIMARY KEY,
    repo      text        NOT NULL,
    start_id  text        NOT NULL DEFAULT '',
    since     timestamptz NOT NULL,
    resets_at timestamptz,
    tried_at  timestamptz,
    freed_at  timestamptz,
    answers   jsonb       NOT NULL DEFAULT '[]',
    launchers text[]      NOT NULL DEFAULT '{}'
);
CREATE INDEX IF NOT EXISTS account_holds_repo ON account_holds (repo);

-- Stops of a person's group grants at a level (#1017; docs/design/access,
-- "Stopping someone at a level" and "Data"): an Owner's "Stop Ana's
-- grants at fabrikam". Group grants at that level count only for sign-ins
-- after at.
--   * level and level_id are kept as grants keep them (level org, level_id
--     the workspace's ID or a code account's key, store.OrgKey);
--   * account_id is the stopped person's Mergepace account;
--   * by and by_login are who stopped them (store.Who), at when.
-- One row per person and level: a newer stop replaces the time, an older
-- one never does. At most 1,000 per level (checked on insert, under the
-- level's lock; the oldest go first, once older than every live session).
CREATE TABLE IF NOT EXISTS grant_stops (
	level      text NOT NULL CHECK (level IN ('org')),
	level_id   text NOT NULL,
	account_id bigint NOT NULL CHECK (account_id > 0),
	by         text NOT NULL,
	by_login   text NOT NULL DEFAULT '',
	at         timestamptz NOT NULL,
	PRIMARY KEY (level, level_id, account_id)
);
-- A person's stops on the levels above a repository, in one query.
CREATE INDEX IF NOT EXISTS grant_stops_account ON grant_stops (account_id);
-- The oldest of a level first, when it is full.
CREATE INDEX IF NOT EXISTS grant_stops_level_at ON grant_stops (level, level_id, at);

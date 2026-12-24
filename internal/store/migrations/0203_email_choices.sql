-- What each person wants Mergepace to email them (#45; docs/email.md): one
-- row per person who ever chose. person is the code host account ID, as in
-- notifications.
--   * choice is nothing, needs (what needs them) or digest (the daily one);
--   * address is where it goes: only ever an address the person confirmed,
--     at confirmed_at ('' before the first);
--   * pending is an address waiting to be confirmed. Its one-time link was
--     sent at asked_at and works until pending_until; pending_hash is the
--     SHA-256 of the link's token, in lowercase hex: the token is never kept;
--   * asks counts the links sent since asks_since, for the daily limit.
-- Deleted with the person's account.
CREATE TABLE IF NOT EXISTS email_choices (
	person        bigint PRIMARY KEY,
	choice        text NOT NULL DEFAULT 'nothing' CHECK (choice IN ('nothing', 'needs', 'digest')),
	address       text NOT NULL DEFAULT '',
	confirmed_at  timestamptz,
	pending       text NOT NULL DEFAULT '',
	pending_hash  text NOT NULL DEFAULT '',
	pending_until timestamptz,
	asked_at      timestamptz,
	asks          integer NOT NULL DEFAULT 0,
	asks_since    timestamptz,
	updated       timestamptz NOT NULL,
	CHECK ((pending = '') = (pending_hash = '')),
	CHECK ((address = '') = (confirmed_at IS NULL))
);

-- Each confirmation link sent: to which address (in lowercase), for whom,
-- when. It counts the people a link went to at one address in the last day,
-- however their email_choices row looks now (emailchoice.PeopleADay). Rows
-- older than a day are deleted as links are sent, so it stays small.
-- Deleted with the person's account.
CREATE TABLE IF NOT EXISTS email_asks (
	address_lower text NOT NULL,
	person        bigint NOT NULL,
	at            timestamptz NOT NULL
);
CREATE INDEX IF NOT EXISTS email_asks_address ON email_asks (address_lower, at);
CREATE INDEX IF NOT EXISTS email_asks_at ON email_asks (at);
CREATE INDEX IF NOT EXISTS email_asks_person ON email_asks (person);

-- Waiting for an owner's yes is remembered (#1795): when someone asks an
-- organization's owner to accept the install, the wait is saved with the
-- person (their code host user ID), so Home says so on any device until it
-- is installed, they press "Stop waiting", or 30 days pass. had/have/many
-- are what they could see when they asked (marks of their repositories, or
-- only how many), so the next visit can tell which one is new. account is
-- the account they asked for, read behind the page from the code host's
-- pending requests (their own request only); '' until it is known.
CREATE TABLE IF NOT EXISTS install_waits (
    user_id  bigint PRIMARY KEY,
    asked_at timestamptz NOT NULL,
    had      text NOT NULL DEFAULT '',
    have     integer NOT NULL DEFAULT 0,
    many     boolean NOT NULL DEFAULT false,
    account  text NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS install_waits_asked ON install_waits (asked_at);

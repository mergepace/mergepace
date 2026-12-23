-- The emails people chose (#46; docs/email.md), sent once each.
--   * email_choices.tz_minutes: the person's time zone, in minutes east of
--     UTC, as their browser said when they saved their choice; the daily
--     digest goes out in their morning;
--   * email_choices.sent_day and sent: how many emails went to them on that
--     day (UTC), for the daily limit;
--   * email_sends: what was emailed to whom. item is the notification's ID,
--     or for a daily digest minus its day (-20261223). A row is added before
--     the send, so a restart or another server copy never sends it twice,
--     and taken out again when the send fails. Kept 40 days, longer than the
--     notifications themselves.
-- Deleted with the person's choice.
ALTER TABLE email_choices
	ADD COLUMN IF NOT EXISTS tz_minutes integer NOT NULL DEFAULT 0,
	ADD COLUMN IF NOT EXISTS sent_day date,
	ADD COLUMN IF NOT EXISTS sent integer NOT NULL DEFAULT 0;
CREATE TABLE IF NOT EXISTS email_sends (
	person bigint NOT NULL REFERENCES email_choices (person) ON DELETE CASCADE,
	item   bigint NOT NULL,
	at     timestamptz NOT NULL,
	PRIMARY KEY (person, item)
);
CREATE INDEX IF NOT EXISTS email_sends_at ON email_sends (at);

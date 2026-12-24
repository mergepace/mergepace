-- Invites sent by email (#655; docs/design/workspace/README.md, "Invites by
-- email"): an invite link (invites) sent to one address.
--   * invites.address is that address, sealed with the server key
--     (secret.Sealer, store.InviteAddressSealID), so the open invites can
--     say who each is for. It is there only while the invite is open:
--     cleared when it is used or withdrawn, and by the hourly clean-up once
--     it has expired. NULL for a link a person sends themself. A rotated
--     key doesn't re-seal it: it lives 7 days at most;
--   * invite_sends counts the invites emailed in the last day, for the
--     limits (internal/invitemail): workspace is the level key of the
--     workspace (as in invites.level_id; a project's invites count for its
--     workspace), person the ID of who sent it (store.Who.ID, as
--     invites.by; '' once that account is deleted). It never holds the address, and it isn't
--     tied to the invite, so withdrawing or deleting one doesn't make room.
--     Rows older than a day are deleted.
ALTER TABLE invites ADD COLUMN IF NOT EXISTS address bytea;
CREATE INDEX IF NOT EXISTS invites_address ON invites (expires) WHERE address IS NOT NULL;
CREATE TABLE IF NOT EXISTS invite_sends (
	workspace text NOT NULL,
	person    text NOT NULL,
	at        timestamptz NOT NULL
);
CREATE INDEX IF NOT EXISTS invite_sends_workspace ON invite_sends (workspace, at);
CREATE INDEX IF NOT EXISTS invite_sends_person ON invite_sends (person, at);
CREATE INDEX IF NOT EXISTS invite_sends_at ON invite_sends (at);

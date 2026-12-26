-- A document connection made by signing in stops when the person who
-- signed in has no role left in the workspace (#1366; docs/design/
-- docsources, "Google Docs: a button first"): their saved sign-in is
-- deleted, and signer_left_at is when Mergepace found they had left, with
-- signer_left their login then, for the admins' Needs you item. NULL
-- while they hadn't. A new secret (connecting again) or "Revoke the
-- secret" ends it. Set by store.DB's MarkSignerLeft only.
ALTER TABLE connections ADD COLUMN IF NOT EXISTS signer_left_at timestamptz;
ALTER TABLE connections ADD COLUMN IF NOT EXISTS signer_left text NOT NULL DEFAULT '';

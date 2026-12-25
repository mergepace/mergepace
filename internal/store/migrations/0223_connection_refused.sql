-- A connection whose source refused its sign-in (#1260; docs/design/
-- docsources, "When a source says no"): refused_at is when a call made
-- for it was first answered "not signed in" (a 401) since the last call
-- that worked; NULL while none was. A call that works after it ends it,
-- and so does a new secret. Set and cleared by store.DB's
-- MarkConnectionRefused, MarkConnectionUsed and the secret updates only.
ALTER TABLE connections ADD COLUMN IF NOT EXISTS refused_at timestamptz;

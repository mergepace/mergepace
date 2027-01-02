-- The link an event points to (#1948): on a review event, the exact review
-- on the code host, as the webhook delivery gave it and checked to be that
-- pull request's review. Outside text: shown as a link, never read by a
-- rule, a limit or an approval. Empty for rows saved before this and for
-- the other kinds: those read as before.
ALTER TABLE events ADD COLUMN IF NOT EXISTS link text NOT NULL DEFAULT '';

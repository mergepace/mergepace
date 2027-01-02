-- Try the app, part 3 (docs/design/kinds/tryit.md, "When it can't try";
-- #1524): a Try the app run that couldn't start the app says so with
-- request_changes and couldnt_try. That is neither an approval nor a
-- request for changes: it holds nothing of its own and starts no builder.
-- findings then holds the run's reason, outside text as before.
ALTER TABLE change_requests ADD COLUMN IF NOT EXISTS couldnt_try boolean NOT NULL DEFAULT false;

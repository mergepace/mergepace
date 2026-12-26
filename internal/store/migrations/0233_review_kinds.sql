-- Kinds of reviewers (docs/design/kinds/README.md, "Data"; #1233): a
-- reviewer start made for one kind keeps the kind's name, so start_info
-- gives that run the kind's text, skills and documents, and the dispatcher
-- starts each matching kind once per commit. '' is the general reviewer,
-- and every start saved before.
ALTER TABLE launcher_starts ADD COLUMN IF NOT EXISTS kind text NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS launcher_starts_kind ON launcher_starts (lower(repo), pr) WHERE kind <> '';

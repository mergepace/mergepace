-- Kinds of builders (docs/design/kinds/builders.md, "Data"; #1248): the
-- kinds of work each claim was given, with what builders are told for each
-- as it was then, so a kind changed later doesn't change work under way.
-- kinds is a JSON list of {name, text}; an empty list is a claim given
-- none. Kept 30 days and at most a cap of claims per repository (the
-- writer trims), and deleted with the repository's data.
CREATE TABLE IF NOT EXISTS claim_kinds (
	repo     text NOT NULL,
	lease    text NOT NULL,
	kinds    jsonb NOT NULL DEFAULT '[]',
	saved_at timestamptz NOT NULL DEFAULT now(),
	PRIMARY KEY (repo, lease)
);
CREATE INDEX IF NOT EXISTS claim_kinds_saved ON claim_kinds (repo, saved_at);

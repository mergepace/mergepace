-- Errors from a team's own app (#569; docs/design/errors/README.md, "What
-- is kept"), as its error tool sent them through a signed webhook.
--   * app_error_kinds: one row per repository (lower case) and kind of
--     error. kind is apperrors.Report.Key: a hash of the type, file and
--     function, or of the tool's group, never of the text. Repeats add to
--     seen, never a row each, and a repository keeps at most
--     apperrors.MaxKinds kinds. text is outside text, kept as data: it is
--     emptied 30 days after last_seen, and the row goes 400 days after it.
--     versions are the newest 20 the kind was seen in, newest last;
--     people the most the tool said one sighting reached. Nothing about
--     people or requests is ever kept.
--   * app_error_days: how often each kind was seen on each day (UTC),
--     deleted with its kind.
-- Both go when an organization's data is deleted.
CREATE TABLE IF NOT EXISTS app_error_kinds (
	repo       text NOT NULL,
	kind       text NOT NULL,
	type       text NOT NULL,
	file       text NOT NULL,
	function   text NOT NULL,
	grp        text NOT NULL,
	text       text NOT NULL,
	fatal      boolean NOT NULL,
	versions   text[] NOT NULL,
	url        text NOT NULL,
	seen       bigint NOT NULL,
	people     bigint NOT NULL,
	first_seen timestamptz NOT NULL,
	last_seen  timestamptz NOT NULL,
	PRIMARY KEY (repo, kind)
);
CREATE INDEX IF NOT EXISTS app_error_kinds_last_seen ON app_error_kinds (last_seen);
CREATE TABLE IF NOT EXISTS app_error_days (
	repo text NOT NULL,
	kind text NOT NULL,
	day  date NOT NULL,
	seen bigint NOT NULL,
	PRIMARY KEY (repo, kind, day),
	FOREIGN KEY (repo, kind) REFERENCES app_error_kinds (repo, kind) ON DELETE CASCADE
);

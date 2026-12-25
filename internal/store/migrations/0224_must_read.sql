-- Must-read skills and documents (#1226; docs/design/mustread/README.md,
-- "Data"). A reference gains the mark: must_read, follow (false: "Stay on
-- this one", the pin never moves by itself) and files (the paths it is
-- for; '{}' is every task). Documents use skill_roles too, for the roles
-- a must-read one is for.
ALTER TABLE agent_references ADD COLUMN IF NOT EXISTS must_read boolean NOT NULL DEFAULT false;
ALTER TABLE agent_references ADD COLUMN IF NOT EXISTS follow boolean NOT NULL DEFAULT true;
ALTER TABLE agent_references ADD COLUMN IF NOT EXISTS files text[] NOT NULL DEFAULT '{}';

-- The versions of a reference an open claim or pull request still uses,
-- with their text, so the builder and its reviewers get the same one after
-- the source moved. At most 3 of each reference (store.MaxReferenceVersions);
-- a version no use holds any more is deleted. reference_id isn't a foreign
-- key: a use outlives the reference being removed from its level.
CREATE TABLE IF NOT EXISTS reference_versions (
	reference_id bigint NOT NULL,
	version text NOT NULL,
	text text NOT NULL,
	size bigint NOT NULL,
	added_at timestamptz NOT NULL,
	last_used timestamptz NOT NULL,
	PRIMARY KEY (reference_id, version)
);

-- Who uses a kept version: repo in lower case, used_by the claim's or the
-- pull request's key, as the caller names it.
CREATE TABLE IF NOT EXISTS reference_version_uses (
	repo text NOT NULL,
	used_by text NOT NULL,
	reference_id bigint NOT NULL,
	version text NOT NULL,
	since timestamptz NOT NULL,
	PRIMARY KEY (repo, used_by, reference_id)
);
CREATE INDEX IF NOT EXISTS reference_version_uses_version ON reference_version_uses (reference_id, version);

-- What counts as received: one row for each run (a claim or a start) and
-- version of a reference, written when get_reference answered with the
-- whole text, or when a worker put it in place (how: 'read' or 'in_place').
-- It replaces the reference_served event as the source for the stats.
CREATE TABLE IF NOT EXISTS reference_reads (
	repo text NOT NULL,
	run text NOT NULL,
	reference_id bigint NOT NULL,
	version text NOT NULL,
	how text NOT NULL,
	at timestamptz NOT NULL,
	PRIMARY KEY (repo, run, reference_id, version)
);
CREATE INDEX IF NOT EXISTS reference_reads_at ON reference_reads (at);

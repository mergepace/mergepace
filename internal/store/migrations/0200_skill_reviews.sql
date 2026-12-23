-- Skills waiting for an admin of their level (#179; docs/design/projects,
-- "Skills: references agents follow", "Who changes them"): adding a skill,
-- changing its when or roles, or accepting a new version of one is a
-- Needs-you item for every admin of that level, "Skill <name> added for
-- <roles> by <account>: Keep · Remove", until one of them decides. Saved
-- here, so a restart or another server copy shows the same items. Keyed as
-- agent_references: the level (server, organization, project, repository)
-- and where at that level (the repository in lower case, or RefAt's
-- org/key). One open item per skill name and level: a later change to the
-- same skill replaces it. A decided item keeps who decided and how, and
-- the audit has the decision too.
CREATE TABLE IF NOT EXISTS skill_reviews (
	id         bigserial PRIMARY KEY,
	level      text NOT NULL,
	repo       text NOT NULL,
	name       text NOT NULL,
	ref_key    text NOT NULL DEFAULT '',
	roles      text[] NOT NULL DEFAULT '{}',
	change     text NOT NULL,
	by_login   text NOT NULL DEFAULT '',
	made_at    timestamptz NOT NULL,
	decided_at timestamptz,
	decided_by text NOT NULL DEFAULT '',
	decision   text NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX IF NOT EXISTS skill_reviews_open ON skill_reviews (repo, level, name) WHERE decided_at IS NULL;
CREATE INDEX IF NOT EXISTS skill_reviews_repo ON skill_reviews (repo);

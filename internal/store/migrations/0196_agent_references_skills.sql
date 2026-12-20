-- Skills: references agents follow (#177; docs/design/projects/README.md,
-- "Skills: references agents follow"). A reference with kind 'skill' is a
-- folder in a repository that teaches agents one kind of work; skill_name,
-- skill_when and skill_roles are typed by the person who added it, never
-- read from the source ('' and '{}' for a document, kind '').
--
-- ref_foreign is set with the other ref_ columns at the first read: the
-- skill's repository belonged to another organization than the level's (a
-- public repository, allowed for skills only). Such a skill's new versions
-- are always held for a person to accept, even after a push to a protected
-- branch, and it stops being served once its repository isn't public.
ALTER TABLE agent_references ADD COLUMN IF NOT EXISTS kind text NOT NULL DEFAULT '';
ALTER TABLE agent_references ADD COLUMN IF NOT EXISTS skill_name text NOT NULL DEFAULT '';
ALTER TABLE agent_references ADD COLUMN IF NOT EXISTS skill_when text NOT NULL DEFAULT '';
ALTER TABLE agent_references ADD COLUMN IF NOT EXISTS skill_roles text[] NOT NULL DEFAULT '{}';
ALTER TABLE agent_references ADD COLUMN IF NOT EXISTS ref_foreign boolean NOT NULL DEFAULT false;

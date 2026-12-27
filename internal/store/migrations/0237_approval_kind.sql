-- Kinds of reviewers, part 4a (docs/design/kinds/README.md, "Approving";
-- #1234): an approval keeps the kind of reviewer its run was started for
-- (launcher_starts.kind), so one kind's approval counts only for that kind.
-- '' is the general reviewer, and every approval saved before this. The
-- same agent name may approve one commit once for each kind, so the kind
-- joins the primary key.
ALTER TABLE approvals ADD COLUMN IF NOT EXISTS kind text NOT NULL DEFAULT '';
ALTER TABLE approvals DROP CONSTRAINT IF EXISTS approvals_pkey;
ALTER TABLE approvals ADD CONSTRAINT approvals_pkey PRIMARY KEY (repo, pr, sha, agent, kind);

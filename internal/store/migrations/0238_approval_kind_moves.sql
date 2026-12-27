-- Kinds of reviewers, part 4b (docs/design/kinds/README.md, "Approving";
-- #1235): a kind's approval stays after a new commit while none of its
-- files changed since. Two facts are saved for it, both by the repository
-- in lower case, so "Delete this organization's data" finds them, and both
-- deleted once older than an approval is kept (approvals.Keep).

-- What changed between an approved commit and a new head, read from the
-- code host once per (repository, pull request, approved commit, new head):
-- builds is whether the head builds on the approved commit, whole whether
-- files is every changed file. For full commit IDs it never changes.
CREATE TABLE IF NOT EXISTS approval_kind_moves (
    repo     text        NOT NULL,
    pr       integer     NOT NULL,
    approved text        NOT NULL,
    head     text        NOT NULL,
    builds   boolean     NOT NULL,
    whole    boolean     NOT NULL,
    files    text[]      NOT NULL DEFAULT '{}',
    saved    timestamptz NOT NULL,
    PRIMARY KEY (repo, pr, approved, head)
);

CREATE INDEX IF NOT EXISTS approval_kind_moves_saved ON approval_kind_moves (saved);

-- Which version of its kind (reviewkinds.Kind.Version) an approval was
-- given for: a kind whose text, files, labels or size changed since is
-- asked again. An approval with no row here never stays.
CREATE TABLE IF NOT EXISTS approval_kind_versions (
    repo    text        NOT NULL,
    pr      integer     NOT NULL,
    sha     text        NOT NULL,
    agent   text        NOT NULL,
    kind    text        NOT NULL,
    version text        NOT NULL,
    saved   timestamptz NOT NULL,
    PRIMARY KEY (repo, pr, sha, agent, kind)
);

CREATE INDEX IF NOT EXISTS approval_kind_versions_saved ON approval_kind_versions (saved);

-- Agents' leftover branches (#1647, internal/branchclean).
--
-- leftover_heads: each branch's head as the last look saw it, and since
-- when that head has been seen, so a branch Mergepace never heard a push of
-- waits from when it was first seen, and one whose head moved waits again.
-- A branch the host no longer lists is forgotten by the next look.
CREATE TABLE IF NOT EXISTS leftover_heads (
    repo     text        NOT NULL, -- lower-case owner/name
    branch   text        NOT NULL,
    head     text        NOT NULL,
    since    timestamptz NOT NULL,
    PRIMARY KEY (repo, branch)
);

-- leftover_looks: each repository's latest look (branchclean.Look as
-- JSON): what turning the setting on would delete, or what was deleted,
-- shown with its age without a read of the code host.
CREATE TABLE IF NOT EXISTS leftover_looks (
    repo      text        PRIMARY KEY, -- lower-case owner/name
    looked_at timestamptz NOT NULL,
    look      jsonb       NOT NULL
);

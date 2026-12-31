-- Kinds of reviewers, part 4b (docs/design/kinds/README.md, "Approving";
-- #1514): a kind of reviewer asks for changes with the tool
-- request_changes, on the exact commit it read, with its findings. The
-- request is saved here, so a restart or another server copy keeps the
-- hold. The repository is kept in lower case, so "Delete this
-- organization's data" finds it; rows older than an approval is kept
-- (approvals.Keep) are deleted. findings is outside text, written by the
-- kind's agent.
CREATE TABLE IF NOT EXISTS change_requests (
    repo     text        NOT NULL,
    id       text        NOT NULL,
    pr       integer     NOT NULL,
    sha      text        NOT NULL,
    kind     text        NOT NULL,
    agent    text        NOT NULL,
    findings text        NOT NULL,
    advice   boolean     NOT NULL DEFAULT false,
    at       timestamptz NOT NULL,
    PRIMARY KEY (repo, id)
);

CREATE INDEX IF NOT EXISTS change_requests_pr ON change_requests (repo, pr, at DESC);
CREATE INDEX IF NOT EXISTS change_requests_at ON change_requests (at);

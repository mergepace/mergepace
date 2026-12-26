-- Tasks a builder gave back as already done (#64): release_claim with
-- reason already_done, a one-line why and the proof. While a row is
-- pending (or done and not ended yet) the task is held for everyone, and
-- Mergepace starts a reviewer to check it; the reviewer's verdict is kept
-- here, so a restart or another server copy starts no second reviewer and
-- hands the task out with the reviewer's reason after a not_done. One row
-- per (repo, task), both in lower case: a later claim replaces it. A save
-- trims rows older than the longest keep and the oldest past a cap. why,
-- proof and verdict are the agents' words, kept as data.
CREATE TABLE IF NOT EXISTS already_done (
    repo           text        NOT NULL,
    task           text        NOT NULL,
    agent          text        NOT NULL DEFAULT '',
    start_id       text        NOT NULL DEFAULT '',
    why            text        NOT NULL DEFAULT '',
    proof          text[]      NOT NULL DEFAULT '{}',
    claimed_at     timestamptz NOT NULL,
    state          text        NOT NULL,
    reviewer       text        NOT NULL DEFAULT '',
    reviewer_start text        NOT NULL DEFAULT '',
    verdict        text        NOT NULL DEFAULT '',
    decided_at     timestamptz,
    PRIMARY KEY (repo, task)
);
CREATE INDEX IF NOT EXISTS already_done_newest ON already_done (repo, claimed_at DESC);

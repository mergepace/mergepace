-- The computers whose worker waited for work (#1860), so the Agents page
-- can list one that left for a day, with the command that starts it
-- again, also after a restart and on every server copy. One row per
-- worker key and repository (lower case): key_id is the access key's ID
-- (its nonce), never the key itself, so two computers with the same name
-- stay two rows and a row goes when its key ends. machine is the
-- computer's name and agent the agent's kind, as the worker said them
-- (cleaned: workerstate.Machine); start is the command that starts it
-- again (workerstate.Start: a plain path, no key); at is when it was last
-- here, saved at most once a minute for each computer. Rows go a day
-- after at, when their key ends, and with their repository or workspace.
CREATE TABLE IF NOT EXISTS worker_computers (
    key_id  text NOT NULL,
    repo    text NOT NULL,
    role    text NOT NULL,
    machine text NOT NULL,
    agent   text NOT NULL,
    start   text NOT NULL,
    at      timestamptz NOT NULL,
    PRIMARY KEY (key_id, repo)
);
CREATE INDEX IF NOT EXISTS worker_computers_repo ON worker_computers (repo, at);
CREATE INDEX IF NOT EXISTS worker_computers_at ON worker_computers (at);

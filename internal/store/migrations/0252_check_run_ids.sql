-- The check run Mergepace made on each commit (#2011): the code host's ID
-- for it (the adapter's own words) and the state it last posted there, so
-- the next post on that commit updates it without reading the commit's
-- check runs first, whichever server copy posts and after a restart.
-- Rows not saved for checkRunIDsKeep are deleted when a new one is saved.
CREATE TABLE IF NOT EXISTS check_run_ids (
    repo_key text        NOT NULL,
    head     text        NOT NULL,
    ref      text        NOT NULL,
    state    text        NOT NULL DEFAULT '',
    saved_at timestamptz NOT NULL,
    PRIMARY KEY (repo_key, head)
);

CREATE INDEX IF NOT EXISTS check_run_ids_saved_at ON check_run_ids (saved_at);

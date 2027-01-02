-- Whether each repository is private, as a read of the code host or a
-- webhook last said it (#1756), and when that was learned. Used only for
-- what a page says ("Who gets it?" on a Knowledge page counts the
-- workspace's public repositories), never for who gets a private file or a
-- rule: those checks ask as before. A restart or another server copy counts
-- from these rows. One row per repository: a rename moves it, a deletion or
-- a removal of the app deletes it, and an organization's deletion deletes
-- its rows.
CREATE TABLE IF NOT EXISTS repo_visibility (
    repo    text        PRIMARY KEY, -- lower-case owner/name
    private boolean     NOT NULL,
    at      timestamptz NOT NULL     -- when the answer was learned
);

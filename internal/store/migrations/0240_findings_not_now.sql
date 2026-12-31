-- "Make this a rule?" on Today (#1550; docs/design/knowledge/README.md,
-- "What is used"): a person pressed Not now on the row of one file pattern
-- of repeated review findings (as review_findings keeps it, such as
-- internal/web/*.go), so Today doesn't offer it again until "until". Saved,
-- so a restart or another server copy keeps it hidden. The repository is
-- kept in lower case; rows past their time are deleted when another is
-- saved. Only the pattern is kept: no review text.
CREATE TABLE IF NOT EXISTS findings_not_now (
    repo    text        NOT NULL,
    pattern text        NOT NULL,
    until   timestamptz NOT NULL,
    PRIMARY KEY (repo, pattern)
);

CREATE INDEX IF NOT EXISTS findings_not_now_until ON findings_not_now (until);

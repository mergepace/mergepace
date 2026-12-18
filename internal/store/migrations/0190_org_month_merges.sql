-- Each organization's merged agent pull requests a calendar month (#90;
-- org_limits.merges_per_month, the monthly merge cap on a shared server).
-- org_month_merges keeps one row per merge, so a delivery saved twice, a
-- restart or another server copy never counts one merge twice:
--   org    lower-case code account owner (the repository's owner)
--   month  the first day of the merge's calendar month (UTC)
--   repo   lower-case owner/name
--   pr     the pull request's number
-- org_month_merge_counts is their count per organization and month, added
-- to in the same statement as each new row, so the dispatcher reads one row
-- rather than counting. Months before the last one go as new merges are
-- saved. Deleting an organization's data leaves them, so it doesn't start
-- its month again.
CREATE TABLE IF NOT EXISTS org_month_merges (
    org   text NOT NULL,
    month date NOT NULL,
    repo  text NOT NULL,
    pr    integer NOT NULL,
    PRIMARY KEY (org, month, repo, pr)
);
CREATE TABLE IF NOT EXISTS org_month_merge_counts (
    org   text    NOT NULL,
    month date    NOT NULL,
    n     integer NOT NULL,
    PRIMARY KEY (org, month)
);

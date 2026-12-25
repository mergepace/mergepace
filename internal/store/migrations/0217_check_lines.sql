-- The Check line of an improver's issue (#915; docs/design/learning/README.md,
-- "The product being built"): only the number named and its direction, read
-- from the issue events Mergepace gets anyway, never the issue's text. One
-- row per issue that has a valid line and the agent-found label:
--   repo   lower-case owner/name
--   issue  the issue's number
--   number one of the numbers a Check line may name (learn.Number…)
--   down   true for "should go down", false for "up"
--   saved  when the line was last seen
-- A row goes when the issue loses its line or the label. The answer is
-- worked out again from saved facts (the issue's merge, deploys and the
-- daily numbers) when an improver starts: nothing of it is kept here.
CREATE TABLE IF NOT EXISTS check_lines (
    repo   text        NOT NULL,
    issue  integer     NOT NULL,
    number text        NOT NULL,
    down   boolean     NOT NULL,
    saved  timestamptz NOT NULL,
    PRIMARY KEY (repo, issue)
);
CREATE INDEX IF NOT EXISTS check_lines_saved ON check_lines (repo, saved DESC);

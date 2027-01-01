-- Tasks a review sent back, before and since a kind of work was on for
-- builders (#1737; docs/design/kinds/builders.md, "Does it help"):
-- store.DB.BuilderKindResults joins each saved merge (merged_pull_files)
-- with its pull request's row (stats_pulls) and the first time an agent
-- took its task (stats_tasks, by pull request). This index finds a pull
-- request's task rounds without reading the whole table. Only adds an
-- index; safe to run again.
CREATE INDEX IF NOT EXISTS stats_tasks_pr ON stats_tasks (lower(repo), pr) WHERE pr > 0;

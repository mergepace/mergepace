-- A second merge train runs on top of the first (#1170, docs/design/launch
-- "Merge planner"): on_train is the running train a train is built on (its
-- base is that train's head), 0 for one built on the base branch. Each
-- repository has at most one running train on the base branch, and each
-- train at most one running train on top of it.
ALTER TABLE merge_trains ADD COLUMN IF NOT EXISTS on_train integer NOT NULL DEFAULT 0;
DROP INDEX IF EXISTS merge_trains_running;
CREATE UNIQUE INDEX IF NOT EXISTS merge_trains_running_on ON merge_trains (repo, on_train) WHERE ended_at IS NULL;

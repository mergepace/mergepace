-- The merge line (#1166, docs/design/launch "Merge planner"): when each
-- pull request was first ready, its waiting time, saved so a train that
-- ends, a new push, a check more than 30 minutes later or a restart keeps
-- its place in line. Null: not ready yet, or its waiting time started
-- again (changes asked, its own tests failed). Marks saved before this
-- start from when they last joined.
ALTER TABLE train_marks ADD COLUMN IF NOT EXISTS first_at timestamptz;
UPDATE train_marks SET first_at = ready_at WHERE first_at IS NULL AND ready_at IS NOT NULL;

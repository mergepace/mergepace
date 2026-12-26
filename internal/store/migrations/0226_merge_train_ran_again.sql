-- A red merge train runs its failed jobs again once, on the same commit,
-- when every failure is a known flaky test or a lost machine (#1169,
-- docs/design/launch "Merge planner"). Saved, so a restart or another
-- server copy never runs it again: a second failure splits the train.
ALTER TABLE merge_trains ADD COLUMN IF NOT EXISTS ran_again boolean NOT NULL DEFAULT false;

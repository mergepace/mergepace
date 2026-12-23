-- Trials of "Mergepace tries changes and keeps what helps"
-- (docs/design/learning/README.md, "Data"; #551): one row per trial, saved
-- so a restart or another server copy goes on with the same trial, its
-- sides and its result, and a change that didn't help isn't tried again for
-- 90 days.
--
-- trials: one row per trial.
--   repo        lower-case owner/name
--   change_key  what changes, as internal/learn names it (the key
--               TriedSince looks for)
--   setting     the setting it changes ('' for instructions)
--   role        the role whose instructions it changes ('' for a setting)
--   source      where the change came from (the helper, a person)
--   goal        what it is meant to make better
--   state       trying, watching (merges watched for 7 more days), kept,
--               dropped, stopped or undone (a kept change undone later)
--   old_value, new_value  the value or text before and tried (JSON)
--   seed        the seed that picks the sides (a uint64 kept in 64 bits)
--   started, ends  when it started and when it is due to end
--   finished    when it ended (NULL while trying or watching)
--   undone      when a kept change was undone (NULL otherwise)
--   why         the numbers it was decided on (learn.Why); '{}' while trying
--
-- One open trial (trying or watching) per repository: trials_open makes the
-- database refuse a second, also from two server copies at once.
CREATE TABLE IF NOT EXISTS trials (
    id         bigserial   PRIMARY KEY,
    repo       text        NOT NULL,
    change_key text        NOT NULL,
    setting    text        NOT NULL DEFAULT '',
    role       text        NOT NULL DEFAULT '',
    source     text        NOT NULL DEFAULT '',
    goal       text        NOT NULL DEFAULT '',
    state      text        NOT NULL CHECK (state IN ('trying', 'watching', 'kept', 'dropped', 'stopped', 'undone')),
    old_value  jsonb       NOT NULL DEFAULT 'null',
    new_value  jsonb       NOT NULL DEFAULT 'null',
    seed       bigint      NOT NULL DEFAULT 0,
    started    timestamptz NOT NULL,
    ends       timestamptz NOT NULL,
    finished   timestamptz,
    undone     timestamptz,
    why        jsonb       NOT NULL DEFAULT '{}'
);
CREATE UNIQUE INDEX IF NOT EXISTS trials_open ON trials (repo) WHERE state IN ('trying', 'watching');
CREATE INDEX IF NOT EXISTS trials_list ON trials (repo, started DESC, id DESC);
CREATE INDEX IF NOT EXISTS trials_tried ON trials (repo, change_key) WHERE state IN ('dropped', 'stopped', 'undone');

-- A repository's trials follow its rename: RenameRepo moves its saved
-- settings row to the new name, and its trials move with it. What was
-- saved under the new name belonged to a repository that had that name
-- before (whose own trials moved when it was renamed), so it goes first and
-- the move can't clash with trials_open and roll the rename back.
CREATE OR REPLACE FUNCTION trials_follow_rename() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    DELETE FROM trials WHERE repo = NEW.repo;
    UPDATE trials SET repo = NEW.repo WHERE repo = OLD.repo;
    RETURN NULL;
END $$;
CREATE OR REPLACE TRIGGER trials_follow_rename AFTER UPDATE OF repo ON repo_settings
    FOR EACH ROW WHEN (OLD.repo IS DISTINCT FROM NEW.repo) EXECUTE FUNCTION trials_follow_rename();

-- Each start keeps its trial and its side ('new' or 'old'): NULL and ''
-- for a start outside any trial, and for every start made before. The
-- first saved is kept (SaveStartTrial). The columns belong to the start's
-- row, so renames and deletes treat them as the row's others.
ALTER TABLE launcher_starts ADD COLUMN IF NOT EXISTS trial_id bigint;
ALTER TABLE launcher_starts ADD COLUMN IF NOT EXISTS trial_side text NOT NULL DEFAULT '';

-- Fixes an operator may press (docs/design/operator/README.md, "What an
-- operator may do"; #826): one of recovery's safe actions on one stuck
-- thing, saved so every server copy shows the same ones and one copy runs
-- each on the repository's dispatcher run.
--
-- operator_fixes: one row per fix.
--   owner, repo     the repository in lower case, and the part before the
--                   slash (as /admin groups them)
--   action, target  the safe action (recovery.Action, never ask_person)
--                   and what it acts on; for_ref the stuck thing it is for
--   state           operator.FixState: offered, asked, suggested (live),
--                   done, refused or gone (ended)
--   offered         when it was first offered; seen when its stuck thing
--                   was last seen
--   suggested_*     who suggested it to the workspace's admins, why, when
--   asked_*         who asked for it to run, why, when
--   taken           when a server copy took it to run (the database's
--                   clock); another copy may take it again 10 minutes on
--   ended, result   when it ended, and what happened, in words
-- At most one live fix per repository, action and target (the partial
-- unique index), across server copies.
CREATE TABLE IF NOT EXISTS operator_fixes (
    id            bigserial PRIMARY KEY,
    owner         text        NOT NULL,
    repo          text        NOT NULL,
    action        text        NOT NULL,
    target        text        NOT NULL,
    for_ref       text        NOT NULL DEFAULT '',
    state         text        NOT NULL,
    offered       timestamptz NOT NULL,
    seen          timestamptz NOT NULL,
    suggested_by  text        NOT NULL DEFAULT '',
    suggested_why text        NOT NULL DEFAULT '',
    suggested_at  timestamptz,
    asked_by      text        NOT NULL DEFAULT '',
    asked_why     text        NOT NULL DEFAULT '',
    asked_at      timestamptz,
    taken         timestamptz,
    ended         timestamptz,
    result        text        NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX IF NOT EXISTS operator_fixes_live ON operator_fixes (repo, action, target)
    WHERE state IN ('offered', 'asked', 'suggested');
CREATE INDEX IF NOT EXISTS operator_fixes_asked ON operator_fixes (repo, id) WHERE state = 'asked';
CREATE INDEX IF NOT EXISTS operator_fixes_owner ON operator_fixes (owner, id DESC);
CREATE INDEX IF NOT EXISTS operator_fixes_ended ON operator_fixes (ended) WHERE ended IS NOT NULL;
CREATE INDEX IF NOT EXISTS operator_fixes_repo_ended ON operator_fixes (repo, ended DESC) WHERE ended IS NOT NULL;

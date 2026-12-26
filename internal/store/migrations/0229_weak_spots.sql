-- Weak spots: Mergepace finds its own problems (docs/design/weakspots;
-- #1414, #1416, #1420, #1421).
--
-- weak_days: how often a spot was seen in one repository on one UTC day,
-- one row per spot and day, never one per thing that happened.
--   repo     lower-case owner/name
--   kind, what  weakspot.Spot: words from Mergepace's own source only
--   version  the server's version when it was counted
--   count    how often it happened; chances how often it could have
-- Kept 90 days.
CREATE TABLE IF NOT EXISTS weak_days (
    repo         text    NOT NULL,
    day          date    NOT NULL,
    kind         text    NOT NULL,
    what         text    NOT NULL,
    version      text    NOT NULL DEFAULT '',
    count        integer NOT NULL,
    chances      integer NOT NULL,
    lost_seconds bigint  NOT NULL DEFAULT 0,
    PRIMARY KEY (repo, day, kind, what)
);
CREATE INDEX IF NOT EXISTS weak_days_day ON weak_days (day);

-- weak_repos: the repositories counted: since when, up to which whole day,
-- and the repository's rough type (weakspot.Types), worked out once a week.
CREATE TABLE IF NOT EXISTS weak_repos (
    repo    text PRIMARY KEY,
    since   date        NOT NULL,
    through date        NOT NULL,
    types   text[]      NOT NULL DEFAULT '{}',
    typed   timestamptz
);

-- weak_off: the workspaces that turned "Help improve Mergepace" off.
CREATE TABLE IF NOT EXISTS weak_off (
    org_id uuid PRIMARY KEY REFERENCES workspaces (id) ON DELETE CASCADE,
    at     timestamptz NOT NULL
);

-- weak_spots: the tasks made from spots. It names no workspace and no
-- repository: only the spot, its issue in the server's own repository, and
-- the numbers its fix is checked against.
--   state    open, live (the fix is merged and a newer version runs) or
--            person (it waits for the operator); then fixed, too_little,
--            not_live or decided
--   tries    how many fixes were checked
--   before_* the CheckDays before it opened
--   closed_at when its issue was closed; live_at when a newer version
--   started after that; ended when it is over
CREATE TABLE IF NOT EXISTS weak_spots (
    id             bigserial PRIMARY KEY,
    kind           text        NOT NULL,
    what           text        NOT NULL,
    issue          integer     NOT NULL,
    state          text        NOT NULL,
    proposal       boolean     NOT NULL DEFAULT false,
    tries          integer     NOT NULL DEFAULT 0,
    before_count   integer     NOT NULL,
    before_chances integer     NOT NULL,
    down           integer     NOT NULL DEFAULT 0,
    opened         timestamptz NOT NULL,
    closed_at      timestamptz,
    live_at        timestamptz,
    ended          timestamptz
);
CREATE UNIQUE INDEX IF NOT EXISTS weak_spots_open ON weak_spots (kind, what) WHERE ended IS NULL;
CREATE INDEX IF NOT EXISTS weak_spots_opened ON weak_spots (opened DESC);

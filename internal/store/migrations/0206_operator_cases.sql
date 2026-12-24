-- Operator cases and the operator's log (docs/design/operator/README.md,
-- "What becomes a case", "What is kept"; #734).
--
-- operator_cases: one row per case.
--   owner      the part of the repository before the slash, in lower case
--              (as /admin groups them); '' for the server's own cases
--   source     operator.Source: stuck, error, report or plan
--   cause      what makes two of them the same case: the stuck kind, the
--              error's key
--   title      a line for the case ('' when the page words it from the
--              source and cause)
--   opened     when it opened (or opened again); last_seen when its cause
--              was last seen; closed when it ended (NULL: open)
--   version    the server's version the cause was last seen on (errors)
--   closed_by  who closed it: '' when Mergepace did; closed_why in words
-- At most one case is open per owner, source and cause (the partial unique
-- index), across server copies.
CREATE TABLE IF NOT EXISTS operator_cases (
    id         bigserial PRIMARY KEY,
    owner      text        NOT NULL,
    source     text        NOT NULL,
    cause      text        NOT NULL,
    title      text        NOT NULL DEFAULT '',
    opened     timestamptz NOT NULL,
    last_seen  timestamptz NOT NULL,
    closed     timestamptz,
    version    text        NOT NULL DEFAULT '',
    closed_by  text        NOT NULL DEFAULT '',
    closed_why text        NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX IF NOT EXISTS operator_cases_open ON operator_cases (owner, source, cause) WHERE closed IS NULL;
CREATE INDEX IF NOT EXISTS operator_cases_owner ON operator_cases (owner, source, cause, closed DESC);
CREATE INDEX IF NOT EXISTS operator_cases_open_id ON operator_cases (id DESC) WHERE closed IS NULL;
CREATE INDEX IF NOT EXISTS operator_cases_closed ON operator_cases (closed) WHERE closed IS NOT NULL;
CREATE INDEX IF NOT EXISTS operator_cases_opened ON operator_cases (opened);

-- operator_case_places: where a stuck-work case's cause is stuck, one row
-- per repository (lower case) and ref, since when. A place goes once its
-- kind is no longer stuck in that repository; a case a person closed keeps
-- its places until then, so it isn't opened again while nothing moved.
CREATE TABLE IF NOT EXISTS operator_case_places (
    case_id bigint      NOT NULL REFERENCES operator_cases (id) ON DELETE CASCADE,
    repo    text        NOT NULL,
    ref     text        NOT NULL,
    since   timestamptz NOT NULL,
    PRIMARY KEY (case_id, repo, ref)
);
CREATE INDEX IF NOT EXISTS operator_case_places_repo ON operator_case_places (repo);

-- operator_log: every operator action: when, who, the owner it was about
-- ('' for the server, or once that owner's data was deleted: owner_gone
-- says when), what, why, and the case (0 for none).
CREATE TABLE IF NOT EXISTS operator_log (
    id         bigserial PRIMARY KEY,
    at         timestamptz NOT NULL,
    by_login   text        NOT NULL,
    owner      text        NOT NULL DEFAULT '',
    what       text        NOT NULL,
    why        text        NOT NULL DEFAULT '',
    case_id    bigint      NOT NULL DEFAULT 0,
    owner_gone timestamptz
);
CREATE INDEX IF NOT EXISTS operator_log_owner ON operator_log (owner) WHERE owner <> '';
CREATE INDEX IF NOT EXISTS operator_log_at ON operator_log (at);

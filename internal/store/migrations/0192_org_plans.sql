-- The plan each organization is on, from a plan provider's verified
-- webhooks (#91). plan_events keeps each applied event's ID, so a replay
-- changes nothing; org_plans is the latest plan per organization (an event
-- older than the saved one is ignored):
--   org               lower-case code account owner
--   merges_per_month  the plan's cap on merged agent pull requests; 0 none
--   hosted_checks     checks with the hosted model included a month
--   ref               the provider's reference for the plan (a subscription)
CREATE TABLE IF NOT EXISTS plan_events (
    id  text        PRIMARY KEY,
    org text        NOT NULL,
    at  timestamptz NOT NULL
);
CREATE TABLE IF NOT EXISTS org_plans (
    org              text        PRIMARY KEY,
    name             text        NOT NULL,
    merges_per_month integer     NOT NULL,
    hosted_checks    integer     NOT NULL,
    ref              text        NOT NULL DEFAULT '',
    changed_at       timestamptz NOT NULL
);

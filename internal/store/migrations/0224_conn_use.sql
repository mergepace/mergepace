-- The database's connections (#1208; docs/design/operator/README.md,
-- "What becomes a case"): over_since is when the use of all server copies
-- went to 80% or more of the most the database allows, NULL while it is
-- under. One row at most, so a restart or another server copy doesn't
-- start the 5 minutes again. Set and cleared by store.DB's MarkConnOver
-- and ClearConnOver only.
CREATE TABLE IF NOT EXISTS conn_use (
    one boolean PRIMARY KEY DEFAULT true CHECK (one),
    over_since timestamptz
);

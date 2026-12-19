-- When each organization's grace after reaching its monthly merge cap
-- began: one row per organization and month, written the first time the
-- dispatcher sees the cap reached, so a restart or another server copy
-- keeps the same 7 days. Months before the last one go as new ones start.
CREATE TABLE IF NOT EXISTS org_cap_grace (
    org        text        NOT NULL,
    month      date        NOT NULL,
    started_at timestamptz NOT NULL,
    PRIMARY KEY (org, month)
);

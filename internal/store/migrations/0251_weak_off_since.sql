-- weak_off.on_from: the first whole UTC day a workspace that turned "Help
-- improve Mergepace" off and on again is counted from. NULL: it is off now.
-- The row stays once it is on again, so no day with any time off in it is
-- counted (docs/design/weakspots/README.md, "Privacy").
ALTER TABLE IF EXISTS weak_off ADD COLUMN IF NOT EXISTS on_from date;

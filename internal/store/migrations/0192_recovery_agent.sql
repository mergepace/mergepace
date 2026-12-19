-- Recovery by the organization's own agent (docs/design/recovery/README.md,
-- "Your own agent"; #139).
--   start_id   the recovery start that works the check out ("" for other
--              helpers, or before the start is made); only that start's
--              answer is taken
--   case_text  the case it was given (Mergepace's own facts and words only)
--   answered   when the start's answer came; NULL until then. One answer
--              per check: a second is refused.
ALTER TABLE recovery_checks ADD COLUMN IF NOT EXISTS start_id text NOT NULL DEFAULT '';
ALTER TABLE recovery_checks ADD COLUMN IF NOT EXISTS case_text text NOT NULL DEFAULT '';
ALTER TABLE recovery_checks ADD COLUMN IF NOT EXISTS answered timestamptz;

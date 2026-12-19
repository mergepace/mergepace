-- The line recovery told people for a check (#164 review): saved so a
-- restart or another server copy shows the same "Stuck" line while the same
-- things are stuck, without asking the helper again. "" when nothing was
-- told.
ALTER TABLE recovery_checks ADD COLUMN IF NOT EXISTS told text NOT NULL DEFAULT '';

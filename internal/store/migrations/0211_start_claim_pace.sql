-- One more reason Mergepace refused the claim a start's run asked for
-- (#816), next to held_claim and held_person (0143): the pace target was
-- reached, so the run was told to wait (held_pace). Such a run claimed
-- nothing through no fault of its own, so the dispatcher doesn't count it
-- as a builder that ended without claiming. Every start made before has
-- the default (not told to wait), so it counts as before; the default
-- needs no rewrite.
ALTER TABLE launcher_starts ADD COLUMN IF NOT EXISTS held_pace boolean NOT NULL DEFAULT false;

-- The machine an agent runs on ("build-1"), kept with its claim, the claim's
-- event and its start next to its program (0246, #1800), so pages can say
-- "Codex on build-1 (alice)" after a restart or on another server copy. What
-- the waiting worker that took the start said: outside text, cut by
-- agentname.Program before it is saved, shown only, never read by a rule, a
-- limit or an approval. Empty for rows saved before this and when not known
-- (a connector session): those read as before.
ALTER TABLE leases ADD COLUMN IF NOT EXISTS machine text NOT NULL DEFAULT '';
ALTER TABLE events ADD COLUMN IF NOT EXISTS machine text NOT NULL DEFAULT '';
ALTER TABLE launcher_starts ADD COLUMN IF NOT EXISTS machine text NOT NULL DEFAULT '';

-- The program an agent runs ("Codex", "Claude Code"), kept with its claim,
-- the claim's event and its start (#1800), so pages can say which agent did
-- the work after a restart or on another server copy. Outside text, cut by
-- agentname.Program before it is saved: shown only, never read by a rule, a
-- limit or an approval. Empty for rows saved before this and when not known:
-- those read as before.
ALTER TABLE leases ADD COLUMN IF NOT EXISTS program text NOT NULL DEFAULT '';
ALTER TABLE events ADD COLUMN IF NOT EXISTS program text NOT NULL DEFAULT '';
ALTER TABLE launcher_starts ADD COLUMN IF NOT EXISTS program text NOT NULL DEFAULT '';

-- Each reference's last good read (#1364): when its source last answered a
-- read of it well, the day its text was read, as people and agents are
-- told it. NULL for one not read well since this was added: nothing is
-- made up for it.
ALTER TABLE agent_references ADD COLUMN IF NOT EXISTS last_good timestamptz;

-- The open pull request that uses a task's kept versions (#1364): 0 while
-- none is known to be open. A task closed while its pull request is open
-- keeps them; that pull request merged or closed ends them.
ALTER TABLE reference_version_uses ADD COLUMN IF NOT EXISTS pull integer NOT NULL DEFAULT 0;

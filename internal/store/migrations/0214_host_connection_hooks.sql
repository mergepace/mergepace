-- Each connected repository's webhook (#837). hook_at is when it was last
-- added or found in place, NULL until then; hook_problem why it couldn't be,
-- in Mergepace's words; hook_next when it is looked at next.
ALTER TABLE host_connection_repos ADD COLUMN IF NOT EXISTS hook_at timestamptz;
ALTER TABLE host_connection_repos ADD COLUMN IF NOT EXISTS hook_problem text NOT NULL DEFAULT '';
ALTER TABLE host_connection_repos ADD COLUMN IF NOT EXISTS hook_next timestamptz NOT NULL DEFAULT 'epoch';
CREATE INDEX IF NOT EXISTS host_connection_repos_hook_next ON host_connection_repos (hook_next);

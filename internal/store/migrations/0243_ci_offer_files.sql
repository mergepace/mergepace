-- More than one agent in CI (#1623): a repository keeps one "Add agents ›
-- CI" offer per workflow file, not one in all, so a second file's offer can
-- wait while the first one's does. Each offer is still replaced only by a
-- newer one for the same file. Rows saved before keep their file's name
-- (mergepace-launcher.yml), so a waiting offer keeps waiting.
CREATE UNIQUE INDEX IF NOT EXISTS ci_launcher_offers_repo_file ON ci_launcher_offers (lower(repo), workflow);
DROP INDEX IF EXISTS ci_launcher_offers_repo;

-- What each kept CI job asks of its runner (its labels), so the runner wait
-- is worked out for each kind of runner: a free kind doesn't hide the line
-- for a full one. Empty for jobs kept before this.
ALTER TABLE ci_jobs ADD COLUMN IF NOT EXISTS labels text[] NOT NULL DEFAULT '{}';

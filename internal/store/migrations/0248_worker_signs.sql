-- A computer that goes to sleep gives its task back (#1861): while a run
-- goes on, its worker sends a sign of life once a minute (POST
-- /api/v1/work/alive), saved here with the start at most once a minute
-- (NoteWorkerSign). NULL: no sign ever (an older worker, or a run that
-- doesn't run on a worker), and such a run is never called quiet.
ALTER TABLE launcher_starts ADD COLUMN IF NOT EXISTS last_sign timestamptz;

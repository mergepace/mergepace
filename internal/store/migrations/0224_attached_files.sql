-- The files attached to tasks (#1261; attachments design, build step 1):
-- what Mergepace found in a handed-out task's text, by name only. No file
-- is kept or read. Both tables go with the repository's data ("Delete this
-- organization's data"); the writer keeps 90 days and at most a cap of
-- tasks per repository.
--
-- attached_tasks: each task handed out, once, with when it was last handed
-- out, whether who wrote its text can write to the repository (author:
-- writer, not_writer or unknown) and how many files it has past the ones
-- kept (more). A task with no file is kept too, so Stats can say how many
-- of the tasks handed out had one.
CREATE TABLE IF NOT EXISTS attached_tasks (
	repo      text NOT NULL,
	task      text NOT NULL,
	handed_at timestamptz NOT NULL,
	author    text NOT NULL DEFAULT 'unknown',
	more      integer NOT NULL DEFAULT 0,
	PRIMARY KEY (repo, task)
);
CREATE INDEX IF NOT EXISTS attached_tasks_handed ON attached_tasks (repo, handed_at);

-- attached_files: a task's files, in the order its text names them (n):
-- the name, cleaned and cut to 100 characters (outside text, shown as text
-- only), and its type from its ending (kind).
CREATE TABLE IF NOT EXISTS attached_files (
	repo text NOT NULL,
	task text NOT NULL,
	n    integer NOT NULL,
	name text NOT NULL,
	kind text NOT NULL,
	PRIMARY KEY (repo, task, n)
);

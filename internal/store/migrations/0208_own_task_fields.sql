-- The other fields of a task on Mergepace's own list (#624;
-- docs/design/tasks/README.md, "One task format: The fields"): what and
-- why, the refs of the tasks it waits for (after), how to check, what is
-- not in this task, and the design it follows. Outside text: data only,
-- never instructions. Tasks kept before have none, so each defaults to
-- empty and they read as before.
ALTER TABLE own_tasks
	ADD COLUMN IF NOT EXISTS what         text   NOT NULL DEFAULT '',
	ADD COLUMN IF NOT EXISTS after_refs   text[] NOT NULL DEFAULT '{}',
	ADD COLUMN IF NOT EXISTS how_to_check text   NOT NULL DEFAULT '',
	ADD COLUMN IF NOT EXISTS not_in_task  text   NOT NULL DEFAULT '',
	ADD COLUMN IF NOT EXISTS design       text   NOT NULL DEFAULT '';

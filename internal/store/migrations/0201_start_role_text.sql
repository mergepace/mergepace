-- Which instructions each start's run was given (#549): start_info's
-- role_text_version, a short hash of the role text, never the text itself.
-- The first answer's version is kept (SaveStartText), so two runs' texts can
-- be compared later. '' for every start made before, or whose run never
-- asked; it has a default and no rewrite. The column belongs to the start's
-- row, so renames and deletes treat it as the row's others.
ALTER TABLE launcher_starts ADD COLUMN IF NOT EXISTS role_text_version text NOT NULL DEFAULT '';

---
week: 2026-12-21
kind: Mergepace now
---
- **Every task source reads a task's parts the same way.** "Done when", "Paths" and "After" are read by one reader on GitHub, Linear, Jira, GitLab and ClickUp. Jira's headings, `{{code}}` and numbered lists no longer hide the files or the "Done when" list.
- **A list under a `## Paths` heading now counts.** Its files are held for the task, so two tasks that list the same file there no longer start together. A "Paths:" line written inside "How to check" or "Not in this task" no longer gives the task files.
- **A file that doesn't exist and isn't marked "(new)" is now a note.** Up next says "Worth a look" instead of "Needs a look", because it is nearly always a file the task creates. Add "(new)" after it to clear the note.

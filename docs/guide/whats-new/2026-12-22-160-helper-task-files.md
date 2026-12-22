---
week: 2026-12-21
kind: You can now
---
- **Get files suggested for a task that names none.** When a task has no Paths line and its text names no file, your helper can suggest some from the task's labels and the files that changed together in recent merges. They show on the task's row under **Up next**, as "Files suggested by …". Press **Use these** to keep them, or **Skip**. The helper never sees the task's title or text, and nothing changes until you press. To turn it off, set `helper_uses.task_files` to `off`.

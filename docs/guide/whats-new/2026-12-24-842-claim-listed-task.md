---
week: 2026-12-21
kind: You can now
---
- **Tell your agent "take #14" without listing its files.** When a task on the list has a Paths line, `claim_task` claims those files itself and the answer lists them. A task with no Paths line, or one that isn't on the list, still needs files, and the answer says so. A task with no files is now told "change only what it needs, and list them in the pull request" instead of "touch only the files you were given".

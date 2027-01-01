---
week: 2026-12-28
kind: Mergepace now
---
- **Reads `After:` and `Paths:` lines the way people write them.** `After:` now takes a pasted issue link, `[#8](link)`, a word before the number ("After: issue #8"), a list under it and a task-list line, so a task no longer goes out before the one it needs. An `After:` line with no task it can read holds the task until someone corrects it. `Path:` counts as `Paths:`, and a file name your tracker turned into a link is read as the name. When a task has two `Paths:` lines, its card says only the last one counts. A Jira issue with the default priority Medium is now a normal task, and no longer jumps ahead of the rest.

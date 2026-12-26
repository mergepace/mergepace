---
week: 2026-12-21
kind: You can now
---
- **List folders that depend on each other, so their pull requests are tested together.** On Rules › Merge safety, under **Wait for a fresh base before merging**, write a group on a line, such as `backend/migrations + backend/db` (or `merging.linked_folders` in `.mergepace.yml`). After a merge that changes one of them, a pull request that changes another waits for fresh tests instead of breaking main. Empty by default; removing a group asks before it saves.

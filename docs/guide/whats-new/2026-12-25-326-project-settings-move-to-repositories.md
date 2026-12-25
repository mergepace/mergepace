---
week: 2026-12-21
kind: Mergepace now
---
- **Keeps a project's settings on its repositories.** Each setting a project had, its rules for agents with their references, and its pause are now set by the workspace on each repository that was in the project, with the project's lock: a locked one can't be changed there, an only-stricter one can only be made stricter. Every repository works as before, the project's rules keep their names, and a paused project's repositories stay paused. Each copied value is in the repository's history. A project no longer takes settings: set them on the workspace or the repository.

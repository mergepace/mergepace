---
week: 2026-12-21
kind: Mergepace now
---
- **A GitLab pipeline that never ran a job no longer keeps a change failing.** One that failed at its start (a mistake in its file, an account not verified yet) stops counting once a newer pipeline on the same commit has jobs. One that failed with a job still counts until that job passes.

---
week: 2026-12-21
kind: Mergepace now
---
- **A failure on main that passes when run again no longer stops merging for 30 minutes.** After a merge, when the commit that failed on main passes on a re-run and nothing else failed since, Mergepace merges again at once and Today says so. A pass on a later commit still waits 30 minutes, and a stop that waits for a person still does.

---
week: 2026-12-21
kind: Mergepace now
---
- **One missed GitHub update no longer stops merging for an hour.** When Mergepace is too busy to take an update from GitHub, it holds its merges in that repository, because the missed update may have been a merge that counts for the merges-per-hour limit. It now asks GitHub which pull requests merged in the last hour, counts them, and merges again, usually within two minutes. If GitHub can't say, merges wait for the full hour as before.

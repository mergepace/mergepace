---
week: 2026-12-14
kind: Mergepace now
---
- **A CI run that didn't finish no longer counts as failing tests.** When a job is cancelled or hits its time limit and only the summary job fails after it, Mergepace starts no fixer. The merge check says "CI didn't finish: re-run once", and with `rerun_stopped_on_pulls` on it runs the failed jobs again once. If the run still doesn't finish, Stuck says CI couldn't run, not that tests failed.

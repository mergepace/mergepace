---
week: 2026-12-21
kind: Mergepace now
---
- **Mergepace no longer merges a pull request by itself while a merge train is testing.** That merge moved the default branch, so the train passed its tests and then merged nothing. The pull request now waits and goes in the next train, for an hour at most. The fix for a red default branch still merges at once. See [Merge queue and trains](../../merge-queue.md).

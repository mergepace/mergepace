---
week: 2026-12-21
kind: Mergepace now
---
- **A merge train no longer includes pull requests that already merged.** A pull request that merged, closed, became a draft or got changes asked while it waited for the next train stayed on the list for up to 30 minutes, so Mergepace could build a train with it and hold the others behind it. It now leaves the list at once. See [Merge queue and trains](../../merge-queue.md).

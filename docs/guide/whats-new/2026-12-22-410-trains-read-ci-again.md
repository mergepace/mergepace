---
week: 2026-12-21
kind: Mergepace now
---
- **A merge train merges soon after its tests pass, even with an app that builds nothing.** Some apps add an empty entry to every commit's checks. When a train's tests finished within 10 minutes, Mergepace still counted that entry as running, and then heard nothing more, so the train could wait for hours. Mergepace now looks again when the wait ends, and each time it checks one of the train's pull requests. See [Merge queue and trains](../../merge-queue.md).

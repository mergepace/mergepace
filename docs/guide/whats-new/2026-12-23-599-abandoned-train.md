---
week: 2026-12-21
kind: Mergepace now
---
- **A restart no longer leaves a merge train that blocks the others for hours.** When a server stopped while it was building or merging a train, that train stayed for 6 hours, and approved pull requests waited behind it. It now ends after 10 minutes, and they go into a new train. See [Merge queue and trains](../../merge-queue.md).

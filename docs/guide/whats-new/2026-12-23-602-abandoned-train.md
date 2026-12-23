---
week: 2026-12-21
kind: Mergepace now
---
- **A restart no longer stops merging for hours.** When Mergepace restarted while it was building a merge train, that train stayed "running" with nothing in it, and no other train started for 6 hours. It now ends after 15 minutes, and its pull requests go into a new train.

---
week: 2026-12-14
kind: Mergepace now
---
- **The merge check catches up within about 2 minutes after CI finishes.** When CI reports that it finished but the code host still shows a job as running, Mergepace looks again after 2 minutes, and keeps doing so for up to 10 minutes, instead of waiting 10 minutes before looking again. A pull request no longer sits on "Waiting for CI to finish" long after its tests passed.

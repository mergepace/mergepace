---
week: 2026-12-14
kind: Mergepace now
---
- **The merge check catches up within about 2 minutes after CI finishes.** When CI reports that it finished but the code host still shows a job as running, Mergepace looks again every 2 minutes, for up to 12 minutes, instead of waiting 10 minutes before looking again. After a Mergepace restart, a pull request that was waiting for CI is looked at again within 10 minutes, even if the "CI finished" message was lost. A pull request no longer sits on "Waiting for CI to finish" long after its tests passed.

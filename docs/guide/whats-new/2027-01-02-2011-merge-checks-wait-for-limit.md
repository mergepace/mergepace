---
week: 2026-12-28
kind: Mergepace now
---
- **Merge checks wait out GitHub's hourly limit.** When the limit is used up, a merge check GitHub refused waits for the reset and goes on by itself right after, instead of trying again every few minutes and giving up after a few tries. The waiting checks are spread over the minute after the reset, so your other repositories on the same installation get their share too.

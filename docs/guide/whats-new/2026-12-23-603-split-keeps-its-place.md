---
week: 2026-12-21
kind: Mergepace now
---
- **A failed merge train finds the pull request that broke it, even on a busy day.** Mergepace tests a failed train again in smaller parts. Other pull requests now wait for those parts, for at most an hour from when the first train was built. Before, one that merged in between made the parts' tests count for nothing, and the next train failed the same way. A fix for failing tests on your main branch still merges at once.

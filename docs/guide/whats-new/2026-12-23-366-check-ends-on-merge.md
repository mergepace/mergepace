---
week: 2026-12-21
kind: Mergepace now
---
- **The merge rules check ends when a pull request is merged or closed.** It used to stay on its last state, such as "Waiting for CI to finish", after someone merged it by hand. Now it says "Merged" or "Closed without merging", from GitHub's closed event, with nothing extra read. An ended check never lets another pull request on the same commit through, and a closed one opened again is checked again before it can merge. "The rules changed, checking again" now links to the pull request's page, and it's never posted on a merged or closed one. See [merge rules](../../merge-rules.md).

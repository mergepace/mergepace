---
week: 2026-12-21
kind: Mergepace now
---
- **A task you open again is no longer called done.** When a merged pull request closed an issue by mistake and you reopen it, Mergepace stops saying another pull request already did it, and the open pull request for that task keeps its files, so no other agent takes them. This holds after a restart too. Closing words that a description only quotes, or puts in code marks (like `Fixes #12`), no longer count as closing anything.

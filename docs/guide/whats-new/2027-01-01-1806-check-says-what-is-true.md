---
week: 2026-12-28
kind: Mergepace now
---

- **The check on a pull request says what is true now.** A pull request that conflicts with main says "Waiting: it conflicts with main", and one a reviewer asked changes on says "Waiting: a reviewer asked for changes", even where the rules would let it merge. While a reviewer agent reads it, the check says so instead of asking you to start one, and it changes as soon as a reviewer is added or asks for changes. Where your rules ask for no review, it says just that. A revert Mergepace merges by itself tells you how to stop it, instead of asking you to merge it.

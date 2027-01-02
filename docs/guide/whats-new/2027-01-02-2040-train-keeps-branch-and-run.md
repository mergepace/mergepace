---
week: 2026-12-28
kind: Mergepace now
---
- **A merge train no longer loses a passing run or leaves its branch behind when the code host can't be reached.** A group of pull requests whose tests passed is only dropped when merge trains are turned off in the settings, not when Mergepace can't read a fact about the repository for a moment. And when a train ends while the code host can't be reached, Mergepace deletes its `mergepace/train/<n>` branch later by itself, after the same wait it uses for other failed reads. See [Merge queue and trains](../../merge-queue.md).

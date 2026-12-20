---
week: 2026-12-14
kind: Mergepace now
---
- **Names what failed on main when it holds merges.** While a run on the default branch fails, the merge rules check and `can_merge` now name it, such as `Waiting: "deploy" failed on main (since 02:55)`, instead of always saying tests are failing. A failing deploy or another workflow that isn't a test reads apart from broken tests, and the answer says what lets merges go on: fix what made it fail and re-run it on main. Merges still wait for any failing run on main, as before. See [How to handle tests failing on main](../how-to/fix-main-when-tests-fail.md).

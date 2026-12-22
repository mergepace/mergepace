---
week: 2026-12-21
kind: Mergepace now
---
- **Today names what failed on main.** While a run on the default branch fails, Today's answer card and the **All repositories** list now name it, such as **"deploy" failed on main**, as the merge rules check already does, instead of always saying tests are failing. The fix-main task an agent gets is named for the run too, such as `Fix "deploy" on main`, so a failing deploy with green tests isn't handed out as "fix the tests". Merges still wait for any failing run on main, and the fix-main task is still handed out for any failing run, as before. See [How to handle tests failing on main](../how-to/fix-main-when-tests-fail.md).

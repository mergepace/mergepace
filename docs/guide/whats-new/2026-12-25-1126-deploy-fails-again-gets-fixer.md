---
week: 2026-12-21
kind: Mergepace now
---
- **A deploy that keeps failing on main gets an agent to fix it.** Before, Mergepace started no agent when only a deploy failed, so every merge waited for a person, even after the re-run failed too. Now a deploy that fails again, on its re-run or on the next commit, is fixed like a failing test, and the fix may merge while main is red. A single failure still starts nothing. After 4 agents tried one commit without success, Mergepace stops and tells you. See [How to handle tests failing on main](../how-to/fix-main-when-tests-fail.md#when-a-deploy-fails-on-main).

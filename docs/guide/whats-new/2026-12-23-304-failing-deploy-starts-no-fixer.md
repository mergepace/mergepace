---
week: 2026-12-21
kind: Mergepace now
---
- **A failing deploy alone no longer starts a fix-main agent.** When the only failing runs on main are workflows that never run on pull requests, such as a deploy, Mergepace names them and waits for a person instead of sending an agent after code that may be fine. Merges still wait until it passes, and a failing test run starts an agent as before. See [How to handle tests failing on main](../how-to/fix-main-when-tests-fail.md#when-a-deploy-fails-on-main).

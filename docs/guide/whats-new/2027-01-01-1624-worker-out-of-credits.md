---
week: 2026-12-28
kind: Mergepace now
---
- **A worker whose agent is out of credits stops being started.** When `mergepace work` (on your computer or in CI) runs Claude Code, Codex, OpenCode or Google Antigravity and the AI provider refuses because the account's credits or allowance ran out, the worker now tells Mergepace, with the reset time when the agent gives one. Mergepace holds that account's starts until then and hands the task to another connected agent meanwhile. A short "slow down" from the provider doesn't count. [Usage: `mergepace work`](../../usage.md#mergepace-work)

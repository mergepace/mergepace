---
week: 2026-12-21
kind: Mergepace now
---
- **Counts a pull request as an agent's by its claim, in every merge rule.** When an agent claimed the task, the rules for agents apply, whatever the branch is called and whoever's account opened the pull request. One that changes files outside its task's `Paths:` waits for a reviewer agent, and with **Agents decide**, one that changes CI or the rules for agents waits until you allow its task on **Today**. Tasks from Linear, Jira, GitLab, ClickUp and Mergepace's own list count too. If more pull requests wait for a reviewer than before, add a `Paths:` line to their tasks. See [merge rules](../../merge-rules.md#outside-its-tasks-paths).

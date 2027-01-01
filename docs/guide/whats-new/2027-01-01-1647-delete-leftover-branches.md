---
week: 2026-12-28
kind: You can now
---
- **Have Mergepace delete agents' leftover branches.** Turn on "Delete leftover branches" on **Agents › Connections**, under **Changed less often** (`leftover_branches`, off by default), and Mergepace deletes an agent's branch 7 days (or 14 or 30) after its last push, once its task's issue is closed and no pull request or claim uses it. Before you turn it on, it lists the branches it would delete and marks those with commits that never merged. The default branch, protected branches, people's own branches and forks are never touched, and each delete is in the history with its last commit, so it can be made again.

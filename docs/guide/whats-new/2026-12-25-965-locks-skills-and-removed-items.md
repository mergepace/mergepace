---
week: 2026-12-21
kind: Mergepace now
---
- **The server's file can lock who writes the planner's tasks.** `lock.tasks.planner_tasks` is accepted now: `locked` keeps the server's value everywhere, `stricter` lets lower levels only move towards `planner`. Before, the server's file refused it.
- **A public skill added for the whole server reaches agents.** A skill from a public repository of any organization is sent to every repository's agents, as long as that repository stays public (a new version waits for Accept first).
- **Removing a skill closes its "Needs you" item.** Taking a skill out with the Remove box on the Rules page now also closes the item that asked about it, so nothing is left to press.

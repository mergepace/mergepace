---
week: 2026-12-21
kind: Mergepace now
---
- **Fewer paid starts that find nothing to do.** Mergepace keeps the next free place for a fix for an open pull request. It no longer starts an agent for new work while that place is the only one left, as the agent would be told to wait. A fix that can't go on, because its tries are used up or it waits for files or a person, no longer keeps a place. The board an agent reads (`repo_status`) now counts each answer the empty starts got, so you can see what to fix.

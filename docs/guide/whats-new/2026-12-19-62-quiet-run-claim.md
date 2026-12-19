---
week: 2026-12-14
kind: Mergepace now
---
- **A claim whose run stopped calling in is given back after 20 minutes.** Before, a run that stalled (for example at a "needs input" prompt) kept its task's files busy for the whole claim time. Now the board says "the run stopped calling in", the task can go to another agent, and the stalled run is told its claim ended if it calls again. A run that keeps calling in keeps its claim.

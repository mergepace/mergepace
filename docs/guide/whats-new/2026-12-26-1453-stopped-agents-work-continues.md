---
week: 2026-12-21
kind: Mergepace now
---
- **Continues the work of an agent that stopped partway.** When an agent runs out of credits, crashes or reaches a time limit, the branch it pushed is saved with the task, wherever the agent runs, and the next builder continues from it instead of starting over. Before, this worked only for agents on your own machines. Mergepace no longer opens a pull request from such a branch itself: the next builder finishes the work first.

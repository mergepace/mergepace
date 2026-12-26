---
week: 2026-12-21
kind: Mergepace now
---
- **Builders push their work as they go.** A builder now pushes its branch after each step that works, not only at the end, so an agent that runs out of credits, crashes or reaches its limit leaves its work behind. The next builder looks for that branch and continues from it. The pull request still opens only when the task is finished.

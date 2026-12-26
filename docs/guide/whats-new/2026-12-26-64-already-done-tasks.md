---
week: 2026-12-21
kind: Mergepace now
---
- **A task that is already done gets closed instead of waiting for you.** When a builder finds a task's "Done when" already holds, it gives the task back as already done, with the tests, files or pull requests that show it. Mergepace starts a reviewer to check that: if it agrees, the task is closed with the reviewer's reason; if not, the next builder gets the task with the reviewer's reason. If no reviewer answers within 6 hours, the task goes back to the queue by itself. Such a give-back no longer counts toward "given back twice". Where Mergepace may not write to issues, the task shows under **Today › Needs you** with one button, **Close it**.

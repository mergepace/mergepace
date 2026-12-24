---
week: 2026-12-21
kind: Mergepace now
---
- **Merges a tracker's task from a branch of any name.** When an agent's pull request says "Fixes LIN-482" for a task it claimed from a connected tracker (or from Mergepace's own list), Mergepace merges it once the rules allow, just as it does for "Fixes #12". Before, it waited for a person unless the branch was named after the task. When it holds a pull request that names no claimed task, it now shows the tracker's form too.

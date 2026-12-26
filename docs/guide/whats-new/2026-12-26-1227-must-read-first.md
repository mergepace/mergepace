---
week: 2026-12-21
kind: Mergepace now
---
- **Agents are told first what they must read.** When a skill or a document is marked must-read, `start_info`, `next_task` and `claim_task` list it at the top, with its version, and say "Read these before you start." A task's builder and every reviewer of its pull request read the same version, even after the source changed. Nothing waits on these reads yet.

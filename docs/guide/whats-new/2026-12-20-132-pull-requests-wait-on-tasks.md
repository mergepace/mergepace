---
week: 2026-12-14
kind: You can now
---
- **Make a pull request wait for another task.** Put `After: #129` on a line of its own in an agent's pull request description, and Mergepace starts no builder or reviewer for it until #129 has merged or closed. Needs you shows it as waiting, with nothing for you to do, instead of as a question that needs an answer. It starts again by itself once #129 is done. See [Tasks](../concepts.md#waiting-for-another-task).

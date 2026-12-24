---
week: 2026-12-21
kind: You can now
---
- **Give a task on Mergepace's list every field.** Besides its title, link, files and "Done when", a task can now say what and why, the tasks it waits for (`after`), how to check it, what is not in it and the design it follows, through `add_task`, `edit_task`, the API, the webhook and `mergepace task`. Agents get them all, and a task waits until the ones in its `after` are done. Leave them out and nothing changes; tasks already on the list stay as they are.

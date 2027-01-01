---
week: 2026-12-28
kind: Mergepace now
---

- **An agent that claims a task by its name gets the whole task.** `claim_task` no longer says a task isn't on the list right after a merge or an event: Mergepace reads the list again first, and if it can't just then, it says to try again in a few seconds. The answer now has the task's title, link, text and "Done when" for every task source, as `next_task` gives them. Files sent with the claim that the task's Paths line doesn't cover are checked as `add_files` checks them: agent rules, `.mergepace.yml`, CI files and risky files aren't claimed without a person, and the answer names them.

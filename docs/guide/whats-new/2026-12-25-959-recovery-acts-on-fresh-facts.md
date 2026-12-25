---
week: 2026-12-21
kind: Mergepace now
---
- **Stuck-work recovery checks again before it acts.** Right before Fix mode merges, brings a branch up to date, asks for one more fixer or runs a check again, it reads what Mergepace saved about that pull request once more, and does nothing if the pull request has moved on. When the server can't ask for a check to run again, the message now says so, instead of saying the code host didn't take it. The helper's suggested cause shows in plain quotes, with no code escapes. An agent's call never waits for the helper any more: on a server that runs on requests, the check runs as its own piece of work. Deleting an organization's data now also deletes the counts of its model connections.

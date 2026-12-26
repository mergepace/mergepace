---
week: 2026-12-21
kind: Mergepace now
---
- **A change closed without merging is handled the same on every code host.** On GitLab, Bitbucket and Azure DevOps it now finishes the repository files task it names, as on GitHub. Closes whose time the host doesn't send are each recorded, and a claim that can't be marked no longer makes the host send the event again.

---
week: 2026-12-21
kind: Mergepace now
---
- **A task on a connected repository now gets a merge decision from its own host.** `can_merge` reads the change, its checks and its reviews from the host the repository lives on, using that group's connection, and no longer fails there. When the host doesn't say something (who wrote a commit, security alerts, files cut off from a long list), Mergepace treats it as not safe yet. The merge check and merging on those hosts aren't done yet.

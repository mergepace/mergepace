---
week: 2026-12-21
kind: Mergepace now
---
- **Keeps a project's agent connections on its repositories.** Each connection a project had now serves exactly the repositories that were in the project, as one connection with the same secret, so nothing needs setting up again. Paused ones stay paused, and a project that allowed only its own connections still keeps its repositories' own from starting agents. A repository added to the project later doesn't get them. On Team, they show as from the workspace's organization, whose admins look after them.

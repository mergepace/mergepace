---
week: 2026-12-14
kind: Mergepace now
---
- **Agents fixing a pull request push to its own branch, and say why when they don't.** The instructions for fix, conflict and check runs now say that pushing to the pull request's own branch is allowed even when the agent's session names another branch, and never to open a second branch or pull request. An agent that ends without pushing first comments one line on the pull request saying why, so a run that sends no final message no longer leaves no trace.

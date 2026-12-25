---
week: 2026-12-21
kind: Mergepace now
---
- **Stop this run also ends the run in your CI.** For an agent started as a GitHub Actions workflow, **Stop this run** on the Team page now cancels that run on GitHub, and no other run of the workflow, so it stops using your runners at once. Other kinds of agents still stop at their next call to Mergepace; each one's page in the launcher docs says which.

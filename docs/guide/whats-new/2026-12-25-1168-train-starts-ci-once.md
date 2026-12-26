---
week: 2026-12-21
kind: Mergepace now
---
- **A merge train starts your CI once.** Mergepace used to start a CI run for each pull request it added to a train, and your CI paid for every one. Now the train's branch is built with commits that skip CI, and one last commit starts the single run that tests the whole train, also for the halves of a train that failed.

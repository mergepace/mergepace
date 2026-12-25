---
week: 2026-12-21
kind: Mergepace now
---
- **After a stop on merging, the first merge train takes every pull request that is ready.** When merging starts again, Mergepace checks the pull requests it held first and builds one train from all that are ready, up to the train size, instead of leaving with the first two and making the rest wait for it to land. It waits at most a minute for a check that doesn't finish, and `repo_status`'s train line says what it is waiting for.

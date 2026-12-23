---
week: 2026-12-21
kind: Mergepace now
---
- **The merge check turns green as soon as your CI does, even with an app that builds nothing.** Some apps add an empty entry to every commit's checks and never run anything for it, and the merge check used to wait 10 minutes for them on every pull request. Now Mergepace waits once, notes that the app builds nothing in that repository, and stops waiting for it on later commits; the merge check's summary names the app. On that first wait the check turns green the moment the 10 minutes end. The app's first real check brings the wait back, and checks your branch requires are always waited for. See [Merge rules](../../merge-rules.md).

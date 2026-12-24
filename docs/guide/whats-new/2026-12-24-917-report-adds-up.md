---
week: 2026-12-21
kind: Mergepace now
---
- **Blames a merge for breaking main only when it did.** When the tests on main fail and then pass on the same commit, the Report no longer counts the merge as one that broke main: those are unreliable tests, listed as such. **What each agent did** now adds up to the number of changes merged at the top. And when most of the time isn't known because Mergepace's check didn't run, the Report says so instead of naming a biggest wait.

---
week: 2026-12-21
kind: Mergepace now
---
- **Required checks that never started show under Needs you.** When a pull request waits only for required checks that never reported on its latest commit (for example because its commit message had `[skip ci]`), it no longer looks like its tests are still running. After 30 minutes it shows under **Needs you** and in `repo_status`, with the checks' names and what to do: update the branch, or push a new commit without the words that skip CI.

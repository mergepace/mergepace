---
week: 2026-12-21
kind: Mergepace now
---
- **Tells agents to fix failed tests.** When a pull request's failed tests are all that keeps it from merging, `can_merge` now says "Its tests fail. Fix them on its branch, then ask again when they have finished." instead of saying a person must change the rules, so agents fix the tests rather than stop and wait. Whether it can merge is decided exactly as before. See [Troubleshooting](../troubleshooting.md#tests-not-passing).

---
week: 2026-12-21
kind: Mergepace now
---
- **Keeps old random test failures out of "Needs you".** A test that failed and then passed on the same commit is now under "suggestions, no rush" on Today, with when it last failed. It leaves once 10 pull requests have merged since then, and comes back if it fails again. When no agent works because no task is ready, Today says so.

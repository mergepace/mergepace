---
week: 2026-12-21
kind: Mergepace now
---
- **Flaky test issues close by themselves once the test is fixed.** Where `flaky: {issues: true}` is on, Mergepace closes the "Flaky test" issue of a quarantined test when a pull request merged into main (or an issue closed as done) names the test or the issue, or when the test's CI job has passed 20 times on main with no failure over at least 7 days. The comment says which. If the test is flaky again, Mergepace opens the same issue again instead of a new one. See [CI](../../ci.md#quarantined-tests).

---
week: 2026-12-21
kind: Mergepace now
---
- **One issue for tests that fail together.** When a CI job names 3 or more flaky tests at once, Mergepace opens one issue for the job that lists up to 20 of them, instead of one issue per test. The same job failing again adds a comment, at most once a day, and opens no second issue.

---
week: 2026-12-21
kind: Mergepace now
---
- **A failed merge train finds the broken pull request in fewer test runs.** When only known flaky tests or lost machines failed, Mergepace runs the failed jobs again once before splitting the train. When one pull request changes the failed test's file (or its folder), the others are tested together first and that one alone after them: one bad pull request in 6 now takes about 4 test runs instead of 8. A pull request still leaves the train only when it fails alone, twice.

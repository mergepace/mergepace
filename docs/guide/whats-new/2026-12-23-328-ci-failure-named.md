---
week: 2026-12-21
kind: Mergepace now
---
- **A failed CI check is named, not called "tests".** When a check such as the duplicate-code step fails on a pull request, the "Mergepace merge rules" check now says which one ("CI failed: test (rest)") and links to it. The stuck list says "The CI check test (rest) has been failing" instead of "Tests have been failing", and a builder sent to fix the pull request is told the same name and link. Nothing extra is read from the git host: the name comes from the CI result Mergepace already has. See [merge rules](../../merge-rules.md).

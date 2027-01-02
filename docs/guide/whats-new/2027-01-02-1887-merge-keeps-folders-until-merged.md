---
week: 2026-12-28
kind: Mergepace now
---
- **A pull request keeps its folders until it has really merged.** When Mergepace merges a pull request, or adds it to the merge queue, other pull requests that change the same folders wait until the code host says it merged, not from the moment Mergepace started the merge. So two pull requests that each passed alone are never let through on the same base.

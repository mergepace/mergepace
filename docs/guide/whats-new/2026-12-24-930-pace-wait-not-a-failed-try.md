---
week: 2026-12-21
kind: Mergepace now
---
- **A builder told to wait for the pace no longer counts as a failed try at requested changes.** Before, two such builders put a pull request on hold until a person pushed. Now they don't count, and a builder starts when the pace allows. After 4 that never got a claim, no more start, and the hold says whether files or the pace was the reason.

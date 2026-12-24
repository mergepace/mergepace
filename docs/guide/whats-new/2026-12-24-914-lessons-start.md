---
week: 2026-12-21
kind: Mergepace now
---
- **Tries a line for builders when reviews keep asking for changes in one folder.** Where *Try changes and keep what helps* is picked, 3 or more pull requests in 14 days with blocking review findings in the same folder now start a trial of "Reviews often ask for changes in `<folder>`: run its tests before you push." It never did before. Only folders your merged pull requests changed count, and no review text is read. See [the texts Mergepace gives agents](../../prompts.md).

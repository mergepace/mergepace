---
week: 2026-12-28
kind: Mergepace now
---
- **Lets a kind of reviewer ask for changes.** A Database, Security or other kind of reviewer now asks for changes with a tool of its own, so Mergepace knows which kind asked. The pull request waits until that kind approves a later commit, or a person approves it; the general reviewer's approval doesn't count for it. A builder is started to fix what it found, and the merge check says "Database: asked for changes on 4f2a91c". An advice only kind's findings show on the check, and nothing waits for them.

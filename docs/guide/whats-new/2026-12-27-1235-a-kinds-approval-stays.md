---
week: 2026-12-21
kind: Mergepace now
---
- **A kind of reviewer isn't asked again when its files didn't change.** After a new commit, a needed kind such as Database reviews again only when one of its own files changed since it approved. Otherwise its approval stays, and the merge rules check says for which commit: "Database: approved 4f2a91c, none of its files changed since". It is asked again when you changed the kind, when the pull request now merges into another branch, or when Mergepace can't tell what changed. The general reviewer is asked again as before.

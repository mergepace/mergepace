---
week: 2026-12-28
kind: Mergepace now
---
- **A group tested together no longer stays on "testing" after its tests passed.** When Mergepace can't read a group's finished tests (the code host's limit is used up, say), it reads them again by itself once the limit resets, and merges or ends the group. A group whose pull requests all close ends even while the code host can't be read, and a group testing for far longer than usual shows under **Stuck** with what happens next.

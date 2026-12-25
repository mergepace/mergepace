---
week: 2026-12-21
kind: Mergepace now
---
- **A deploy that predates your fix no longer says an error is fixed.** After a fix for an error from your app merges, Mergepace only counts a deploy of a commit it first saw more than a minute after the merge. A commit seen a few seconds after the merge, which the two clocks could place on either side of it, is no longer taken to hold the fix.

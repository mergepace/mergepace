---
week: 2026-12-28
kind: Mergepace now
---
- **A reviewer run that ends without a verdict no longer leaves a pull request waiting.** When a reviewer for a kind of change (such as Database or Security) stops with no approval and no request for changes, Mergepace starts that reviewer again for the same commit. It does this at most twice, so a review that keeps failing can't start runs forever.

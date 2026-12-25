---
week: 2026-12-21
kind: Mergepace now
---
- **On GitLab, Mergepace's merge check can change its words while it waits.** Before, a waiting check posted twice on one commit (for example from "needs a person" to "needs a reviewer agent") was refused by GitLab and tried again and again, and no reviewer was started meanwhile. Now the new words are posted, and the commit never shows the check as passed in between.

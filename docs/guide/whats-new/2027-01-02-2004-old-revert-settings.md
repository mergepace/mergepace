---
week: 2026-12-28
kind: Mergepace now
---
- **Two settings that did nothing are gone.** `revert.enabled` and `revert.max_age_minutes` never undid a merge. A settings file that still has a `revert:` section keeps loading, and the section is ignored. To have Mergepace undo a merge that breaks main, use `merge.auto_revert`, which stays off unless you turn it on.

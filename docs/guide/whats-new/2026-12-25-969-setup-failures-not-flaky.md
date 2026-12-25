---
week: 2026-12-21
kind: Mergepace now
---
- **A job that failed before its tests ran is no longer called a flaky test.** When a CI machine can't pull an image or fails in another setup step and the job passes on a re-run, Mergepace opens no "Flaky test" issue for it, reopens none and adds no comment.

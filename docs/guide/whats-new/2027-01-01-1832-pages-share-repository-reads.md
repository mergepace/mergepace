---
week: 2026-12-28
kind: Mergepace now
---

- **Pages open faster and use fewer GitHub calls.** The parts of a page, and pages opened at the same moment, now share one read of the repository and of a branch's latest commit, and use it again for up to 15 seconds, so the first open of Today asks GitHub about the repository once instead of many times. Each answer is shared only with reads made with the same sign-in, and a change to the repository or a push to the branch drops it at once. Merges, approvals, access checks and anything Mergepace writes still read GitHub fresh.

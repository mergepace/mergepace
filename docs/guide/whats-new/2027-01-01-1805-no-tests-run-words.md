---
week: 2026-12-28
kind: Mergepace now
---

- **Says to run the tests when none ran, not to change the rules.** When no test has run on a pull request's commit, Mergepace now says "No tests have run on this commit. Start them, or add a test run, then ask again.", and when its tests were stopped or cancelled, "Its tests were stopped. Run them again." Agents, the check on the pull request and **Needs you** get the same words. Only rules that would never let it merge still say a person can change them. What may merge is unchanged.

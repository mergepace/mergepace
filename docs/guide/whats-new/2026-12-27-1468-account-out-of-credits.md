---
week: 2026-12-21
kind: Mergepace now
---
- **An agent account out of credits waits as one, and starts again by itself.** When a run says its plan is used up, Mergepace now holds every connection whose runs sign in as that account, in every repository, without marking any of them broken. One start checks whether the credits are back, made only when there is builder work: at the reset time the run reported, or 30 minutes after the stop and then every hour (once a day while the reset is more than a day away). If the repository that stopped can't make it, another repository using that account does. As soon as a run of that account calls in, its connections start again over the next few minutes, never all at once. The starts a day, the pace, a pause and Watch only still hold.

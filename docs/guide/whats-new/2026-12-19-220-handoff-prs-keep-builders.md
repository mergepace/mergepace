---
week: 2026-12-14
kind: Mergepace now
---
- **Pull requests that Mergepace opens for a builder keep getting builders.** On a busy repository, a few hours after Mergepace opened one, it stopped starting builders for its requested changes, failing tests or missing checks, without saying why. Mergepace now remembers that it opened them for 30 days, also across restarts.

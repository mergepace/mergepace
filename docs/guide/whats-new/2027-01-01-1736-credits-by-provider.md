---
week: 2026-12-28
kind: Mergepace now
---
- **One AI provider out of credits no longer stops your others.** When a run stops because its account's credits ran out, Mergepace now holds only the connections that use that provider's account: those of the same agent and login. Agents of another provider that sign in with the same login keep working, and can take the interrupted task over. An agent that runs several providers' models can say which one refused (`provider` on its final usage report); without it, only its own connection waits. [When an account runs out of credits](../../launchers/README.md#when-an-account-runs-out-of-credits)

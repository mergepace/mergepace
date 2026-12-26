---
week: 2026-12-21
kind: Mergepace now
---
- **A usage report no longer ends a run that is only waiting.** When an agent reports its usage through the connector, Mergepace now keeps its task and files until the agent has been silent for 15 minutes, so a builder waiting for a long test run no longer loses its task to a second builder. A task given back because its run ended shows "Run ended" on its page, not "Handed in", unless its pull request was open then.

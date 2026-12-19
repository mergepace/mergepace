---
week: 2026-12-14
kind: You can now
---
- **Your own agent can work out why work is stuck.** Pick it with `recovery.helper: agent` and `recovery.connection: <connection ID>` (one of your agent connections on the Team page). When work is stuck, Mergepace starts that connection once in a recovery run; the run reads what is stuck and answers once, and Mergepace checks the answer against what is stuck by then before it tells you or does one safe action. The run's key can only read the case and answer: it can't take tasks, push, review or merge. If no answer comes within 30 minutes, or the connection is paused or gone, a person is told instead. See [the settings file](../reference/settings-file.md#recovery).

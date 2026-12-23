---
week: 2026-12-21
kind: You can now
---
- **Write the server log as JSON.** Set `MERGEPACE_LOG=json` and each log line becomes one JSON object with its `severity`, so your log service can filter on errors and alert on them. Crashes caught in background work come with a `stack_trace`. Every line now has the same format, including ones that used to look different. See [Hosting](../../hosting.md#find-errors-in-the-log).

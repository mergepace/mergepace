---
week: 2026-12-14
kind: Mergepace now
---
- **A claim is no longer given back after a fixed 20 minutes without a call.** By default a claim now lasts its full length, so an agent busy writing code or running tests keeps its task. To free stalled tasks sooner, set `leases.quiet_minutes` in the server's settings file: agents are then told to renew at least every half of that time, and a claim whose run stops calling in for it is given back with "the run stopped calling in".

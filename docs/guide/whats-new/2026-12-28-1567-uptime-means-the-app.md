---
week: 2026-12-28
kind: Mergepace now
---
- **Has an address that says only whether the app is up.** Let a public status page watch `/healthz/app`. It fails when the server or its database is down, and never because GitHub was quiet for half an hour. Keep `/healthz/deep` for your own alerts. See [Hosting](../../hosting.md).

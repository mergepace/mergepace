---
week: 2026-12-21
kind: Mergepace now
---
- **The merge check names the app it is waiting for.** When the only thing left is an app that made a check suite on the commit but no checks yet (some apps do that for pushes they don't build), the "Mergepace merge rules" check now names it, for example "Waiting up to 10 min for Cloudflare Pages to start (no checks from it yet)", instead of "Waiting for CI to finish". The wait is the same: up to 10 minutes from the push, then the app isn't waited for on later commits until it makes a check. See [merge rules](../../merge-rules.md).

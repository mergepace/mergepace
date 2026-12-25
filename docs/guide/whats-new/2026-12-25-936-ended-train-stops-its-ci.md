---
week: 2026-12-21
kind: Mergepace now
---
- **A merge train that ends without landing stops its CI.** When main moved under a train, a pull request left it, or its tests failed, Mergepace cancels that train's runs that are still queued or running, on its own branch only, so the next train doesn't wait for test machines. Nothing else is cancelled, and a train that landed is left alone. On GitHub this needs Actions: read and write; without it the old run goes on, as before.

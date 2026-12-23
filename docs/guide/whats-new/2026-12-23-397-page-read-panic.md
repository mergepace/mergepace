---
week: 2026-12-21
kind: Mergepace now
---
- **One page that can't be read no longer stops the server.** When reading a repository's data for a page failed in an unexpected way, the whole server could stop and start again. Now only that read ends: the page keeps its last data, and the next visit tries again.

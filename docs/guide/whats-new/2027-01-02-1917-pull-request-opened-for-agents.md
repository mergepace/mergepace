---
week: 2026-12-28
kind: Mergepace now
---

- **Opens the pull request when an agent pushed its work but couldn't open it.** It is on where agents may take tasks and nobody set it, in repositories already connected too; in **Watch only** nothing is opened. Before the first one in a repository, **Needs you** says so, with **Turn off** and **Keep it on**; nothing is opened for 24 hours after that, unless someone presses **Keep it on**. An "off" someone chose stays off, and `handoff.open_pull_request: false` in a repository's own `.mergepace.yml` now keeps it off too. Approving a computer no longer says it turns this on where it is on already. To change it later: **Merging › An agent can't open its pull request**.

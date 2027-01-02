---
week: 2026-12-28
kind: Mergepace now
---

- **Runs failed or stopped tests once more by itself.** Where nobody set them, the three re-runs (on main, a pull request's run that stopped by itself, and a test a builder reports as flaky) are on where agents may take tasks and the GitHub App already has **Actions: read and write**, in repositories already connected too. Without that permission they stay off and nothing asks you for it; in **Watch only** nothing is run again. Before the first one in a repository, **Needs you** says so; nothing is run again for 24 hours after that, unless someone presses **Keep them on**. An "off" someone chose stays off, and `false` in a repository's own `.mergepace.yml` now keeps it off too. Each run or commit is still run again at most once. To change them later: **Merging › Tests fail at random**.

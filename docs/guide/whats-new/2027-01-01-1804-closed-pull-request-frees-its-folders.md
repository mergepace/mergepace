---
week: 2026-12-28
kind: Mergepace now
---

- **A pull request that won't merge stops holding up the others in its folders.** When several pull requests in one folder are ready, one goes first and the others say "Waiting: #N merges first". If #N is then closed without merging, gets a new commit, or can't merge any more, the others are checked again at once and the next one goes through, instead of waiting up to 10 minutes. #N, reopened or on its new commit, waits its turn behind them.

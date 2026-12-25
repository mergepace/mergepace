---
week: 2026-12-21
kind: Mergepace now
---
- **Check lines on improver issues get an answer.** When an issue labelled `agent-found` has a line such as `Check: reviewer wait should go down`, Mergepace compares the 14 days after its pull request went live with the 14 days before, and the next improver run sees the result once: "looks better", "no clear change" or "looks worse", with the numbers. Mergepace keeps only the number and its direction, never the issue's text, and the answer changes no label, approval or merge rule.

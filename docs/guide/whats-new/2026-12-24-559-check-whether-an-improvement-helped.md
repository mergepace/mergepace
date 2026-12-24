---
week: 2026-12-21
kind: Mergepace now
---
- **The improver can check whether its own fix helped.** An issue it files may carry one line, `Check: reviewer wait should go down` (or `up`). 14 days after the issue's pull request is live, Mergepace compares the 14 days after with the 14 before, once, and the next improver run gets the answer with the numbers: "looks better", "no clear change" or "looks worse". It is before and after only, so it never says the pull request caused the change, and it changes no label, approval or merge rule.

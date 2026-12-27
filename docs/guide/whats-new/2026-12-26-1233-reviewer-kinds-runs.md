---
week: 2026-12-21
kind: Mergepace now
---
- **Kinds of reviewers get a run of their own.** Where you turned on a kind of reviewer (Database, Security, Tests and so on), a pull request that changes its files now gets a reviewer of that kind beside the general one, once per commit, on the connections you already have. It reads the change for that kind only, with the kind's text and the rules, skills and documents for `reviewer/<kind>`, and writes one comment. For now that comment is advice: it can't approve and nothing waits for it. A strong kind waits for a strong reviewer connection, and the repository's page says so.

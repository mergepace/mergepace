---
week: 2026-12-14
kind: Mergepace now
---
- **Everything in Stuck now gets looked into.** Before, Mergepace looked into stuck work only when main was failing or its own rules' fix didn't help. Now every item in **Stuck now** (a pull request waiting for a review, a quiet claim, a merge conflict, and the rest) is looked into once it has been stuck for **Recover after**, and you see the cause under **Needs you**. The helper only sees what kind of thing is stuck, its number and for how long. Only something newly stuck starts another check, so this doesn't use up the month's checks. Things only a person can clear, such as a question waiting for an answer, go straight to **Needs you** each time one comes up, without asking the helper or counting a check.

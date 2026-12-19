---
week: 2026-12-14
kind: You can now
---
- **Let Mergepace fix some stuck work itself.** With stuck-work recovery set to Fix, Mergepace can now take three safe steps on its own when work stays stuck: hand a set-aside task out again, bring a failing pull request with no fixer up to date with its base branch (only where branch updates are on), and check a green, approved pull request's merge again. Each step runs at most once for the same stuck state and counts toward the day's limit, and the line that says why work is stuck also says what Mergepace did. Tell, the default, still only tells you.

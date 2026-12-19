---
week: 2026-12-14
kind: You can now
---
- **Let Mergepace fix some stuck work itself.** With stuck-work recovery set to Fix, Mergepace can now take four safe steps on its own when work stays stuck: hand a set-aside task out again, pause a connection whose last three agents ended at once or never started (you resume it on the Agents page), bring a failing pull request with no fixer up to date with its base branch (only where branch updates are on), and check a green, approved pull request's merge again. Each step runs at most once for the same stuck state and counts toward the day's limit. The line that says why work is stuck shows the helper's suggestion in quotes and, apart from it, what Mergepace did; if the same work is still stuck later, it says so and names what was tried. Tell, the default, still only tells you.

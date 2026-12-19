---
week: 2026-12-14
kind: You can now
---
- **Let Mergepace fix some stuck work itself.** With stuck-work recovery set to Fix, Mergepace can now take these safe steps when work stays stuck: hand a set-aside task out again; bring a failing pull request with no fixer up to date (where branch updates are on); check a green, approved pull request's merge again; pause a connection whose last 3 runs ended at once or never called in (a person resumes it); ask another app's unfinished check to run again; and ask for one more fixer on a failing pull request, using one of its remaining tries. Each step runs once for the same stuck state and counts toward the day's limit. The "Stuck" line shows the helper's suggestion in quotes, what Mergepace did, and "Already tried: …" when the same thing comes back. Tell, the default, only tells you.

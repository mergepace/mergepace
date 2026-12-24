---
week: 2026-12-21
kind: Mergepace now
---
- **Mergepace tries more agents at once, fewer open pull requests per folder, and its own two changes before it keeps them.** Where an admin picked "Try changes and keep what helps", Mergepace now also tries one more agent at once when tasks wait for an agent, and one fewer open pull request per folder when pull requests wait behind each other in a folder, on half of 14 days, and keeps the change only if tasks went from start to merged at least 20% faster on its days. Turning on "Folders with nothing open first" and "One pull request at a time" for a file are tried the same way first, instead of being made at once; a task handed out first is still made at once and says "Not measured". The problem with the most waiting goes first, one trial at a time. A kept number is looked at again after 30 days and put back if it no longer helps, unless an admin changed it since.

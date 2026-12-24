---
week: 2026-12-21
kind: Mergepace now
---
- **Mergepace tries more reviewers at once, and keeps it only if it helps.** Where an admin picked "Try changes and keep what helps" and the server offers it, and the Report shows that pull requests wait for the reviewer agent, Mergepace tries one more reviewer at once on half of the next 14 days (inside the range you set) and keeps your saved value on the others. After 7 more days of watching merges it keeps the new value only if reviews waited at least 20% less on its days and nothing got worse; otherwise your value stays. Your saved setting doesn't change while it tries. A trial stops at once if main breaks twice on its days, an admin changes the setting, a level above locks it, or everything is paused. The server's `suggestions.ranges` now counts too.

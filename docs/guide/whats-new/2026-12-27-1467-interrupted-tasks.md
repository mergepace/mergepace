---
week: 2026-12-21
kind: Mergepace now
---
- **A task whose agent stopped is picked up again, not counted against it.** When a run stops while it holds a task (out of credits, a time limit, a crash) and leaves no pull request, Mergepace now keeps the task's files for it and hands it out first among the tasks of its label, so the next agent continues it. Such a stop no longer counts toward "given back twice". Only a task whose runs stopped 3 times in a row with nothing new pushed waits for a person, with **Hand it out again** on Today as before, and Today and the Work board say its runs stopped. A review whose run stopped before giving a verdict is handed out again at once, and no longer counts toward the two reviewers that end without one.

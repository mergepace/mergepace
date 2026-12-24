# How to read the Report

Open **Full report** from **Today › This week**. Every detail is in
[The Report in detail](../reference/report-in-detail.md).

From the top:

- **Your week** (or **Your month**): the days it covers and the repository.
  **Week / Month** beside it switches the whole page.
- **The answer**: one sentence. How many changes agents merged, up or down
  on last week, and the one thing to fix (main broken for a while, or the
  biggest wait).
- **Suggestion**: the one change most worth making. **Apply** opens the
  setting; **Skip** shows the next one. All of them are under **What to
  change**. It needs 5 agent pull requests in the period.
- **Four charts**, each with its numbers for screen readers too:
  - **Changes merged per day**, with last week's daily average as a dashed
    line.
  - **Where a change spends its time**: writing, tests, review and waiting
    in line, for an average change.
  - **Was main green?**: a row a day, a cell an hour (UTC); red is broken.
    It links to **Make one task** when there is one to make, or to the tests
    that fail at random.
  - **What each agent did**: pull requests merged, one bar per agent.
- **What to change** (folded): every suggestion, problems first, each with
  **Why this?** and one link. Small, safe ones Mergepace makes itself, with
  **Undo** for 7 days; the fold opens by itself while there is one to undo.
  When tasks wait on one task, the suggestion follows the **After:** lines
  to the first thing nobody can take and names that, with the same choices
  as **Needs you**. A suggestion to require Mergepace's check says it
  can't be done here when your code host's plan doesn't allow it.
- **For engineers** (folded): the flow, **Numbers** (merged a day, ready to
  merged, merged first time, runs wasted, main green and biggest wait, each
  against the days before; "Updated" says when they were worked out), the
  **More** lines (undone within 7 days, needed a person, agents busy, test
  minutes per merged, tokens per merged), **Where the time went**, **Wasted
  work**, **Usage**, **Agents**, **Tests on main**, **Files changed by
  several pull requests**, **Everything that happened** (filterable;
  **Changes and actions** goes back 400 days) and **GitHub calls**.
- **Download (JSON)**: the same numbers as a file.

Few pull requests yet? A note says so: the numbers are right, just not yet
useful.

Next: [Troubleshooting](../troubleshooting.md).

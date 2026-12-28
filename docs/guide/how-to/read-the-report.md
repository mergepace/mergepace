# How to read the Report

Open **Report**, the last tab. **Full report** on **Today › This week** leads
there too. Every detail is in
[The Report in detail](../reference/report-in-detail.md).

It answers one question: how did the week go, and what could be better?
**Week / Month** switches the whole page. Under it is the answer in one
sentence: how many changes agents merged, up or down on last week, and the
one thing to fix. Then seven rows. Each says its number, and opens its chart
and details in a side panel.

**What happened**

- **Changes merged**: a bar a day, with last week's daily average as a dashed
  line; **Numbers** and the lines under them, each against the days before;
  **Everything that happened** (filterable; **Changes and actions** goes back
  400 days); and **Download (JSON)**. While Mergepace only watches, also what
  it would have done.
- **Where time goes**: an average change's time, part by part. **Waiting for
  an agent** and **Waiting to merge** are two parts: more agents help only
  the first. Under it: the flow, **Where the time went**, runs saved by
  merging together, and files changed by several pull requests.
- **Was main working?**: a row a day, a cell an hour (UTC); red is broken.
  Under it: when and why it failed, tests that fail at random, and errors
  from your app.
- **What each agent did**: pull requests merged, and every agent's numbers.
- **Tokens**: **Usage**, **Wasted work**, ways to use fewer tokens, and
  **GitHub calls**.

**What could be better**

- **What Mergepace learned**: what it tries now and what it kept, with
  **Stop** or **Undo**; the small, safe changes it made itself, with **Undo**
  for 7 days; and what it fixed by itself.
- **Suggestions**: the one change most worth making. **Apply** opens the
  setting; **Skip** shows the next one. All of them are under **What to
  change**, problems first, each with **Why this?** and one link. It needs 5
  agent pull requests in the period. When tasks wait on one task, the
  suggestion follows the **After:** lines to the first thing nobody can take
  and names that, with the same choices as **Needs you**. A suggestion to
  require Mergepace's check says it can't be done here when your code host's
  plan doesn't allow it.

Few pull requests yet? A note says so: the numbers are right, just not yet
useful.

Next: [Troubleshooting](../troubleshooting.md).

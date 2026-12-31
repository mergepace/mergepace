# The Report in detail

Every detail. For the short version, read [How to read the Report](../how-to/read-the-report.md).

Open **Full report** from **Today › This week**, or go to
`/r/<owner>/<name>/report`. **Back to Today** is at the top. The page
answers one question in a sentence, then shows seven rows. Each row says its
number and opens its chart and details in a side panel with an address of its
own:

| Row | In its panel |
|---|---|
| **Changes merged** | The bars, **Numbers**, what Mergepace would have done, **Everything that happened**, **Download** |
| **Where time goes** | The parts of a change's time, **Flow**, **Where the time went**, runs saved by trains, **Files changed by several pull requests** |
| **Was main working?** | The hours, **Tests on main**, **Time the default branch was broken**, **Flaky tests**, **Quarantined tests**, **Errors from your app** |
| **What each agent did** | The bars, **Agents**, **New tasks** |
| **Tokens** | Ways to use fewer tokens, **Usage**, **Wasted work**, **GitHub calls** |
| **What Mergepace learned** | The trials, the changes Mergepace made with **Undo**, **Mergepace fixed by itself** |
| **Suggestions** | The first suggestion, **What to change** |

When new numbers take a moment to work out, the page shows the last finished
ones first and says so, such as "Numbers from 5 minutes ago · updating". The new
ones replace them by themselves.

An old link to one part (`/report#github-calls`) opens the panel it is in.
What each part says:

- **Week / Month** picks 7 or 30 days; the page and its panels cover that
  period, and the days are named under the answer. Links to 3 or 14 days
  (`?days=3`, `?days=14`) still open.
- **The answer**: "Agents merged 164 changes, up 22% on last week." A
  change under 20% reads "about the same as last week", as on Today, and
  three times as many or more reads "up from 14 last week". For a
  month it says "in the last 30 days" instead of comparing. Under it, the
  one thing to fix: "The one thing to fix: main was broken for 18.7 h, and
  3 tests fail at random." when main's tests failed for at least 5% of the
  period, or no wait is known; else the biggest wait ("The biggest wait: the
  reviewer agent, 31% of all waiting.").
  Until Mergepace has counted anything, it gives GitHub's count of all pull
  requests merged instead. Under it, once the repository has had its first
  agent pull request merged, one more line says how long that took: "First
  agent pull request merged 2.2 h after the first run." It counts from the
  first run (when Mergepace was set up on the repository) and doesn't
  change with the period. It needs an agent to have taken a first task in
  between, so it is left out, never shown as 0, for a repository that was
  already running before the first run existed and for one with no merged
  agent pull request yet.
- **Suggestion**: the first suggestion of **What to change** that you can
  make (not one Mergepace already does). **Apply** opens the page where the
  change is made; nothing changes until you save it there. **Make one task**
  shows beside it when the suggestion has one. **Skip** shows the next
  suggestion (nothing is saved; reload the Report without `skip` to start
  again); after the last one the card says "No more suggestions for now".
- **The charts**, one in each of the first four panels. Each is drawn from the numbers the Report
  already saved, so it shows at once, and each says its numbers to screen
  readers:
  - **Changes merged**: a bar a day of pull requests from agents
    merged (the same count as **Numbers › Merged**), with a dashed line at
    last week's daily average.
  - **Where time goes**: the whole time of the pull requests
    from agents that ended in the period (merged or closed), divided by how
    many they are. A pull request still open, however long it has waited,
    counts for nothing here until it ends, so a week and a month over the
    same changes give the same average. (**Where the time went**, below,
    does count open ones.) The parts are **Waiting for an agent**,
    **Writing**, **Tests**, **Review** and **Waiting to merge**, in minutes, or hours for long changes. The line above says the
    average change from start to main. It needs 5 pull requests from agents.
  - **Was main working?**: a row a day, a cell an hour (UTC). Red means main's
    tests were failing at any time in that hour; today's row stops at the
    current hour. It uses the times Mergepace saved; without them, the
    failing runs read from GitHub. The line under it links to **Make one
    task** when a suggestion has one, else to **Flaky tests**.
  - **What each agent did**: one bar per agent that writes code, the most
    pull requests merged first (reviewers are in the **Agents** table). Agents
    that merged nothing share one line. The rows add up to the number at
    the top: **Agent not known** is the pull requests no agent took a task
    for.
- **Flow**: the steps a pull request from an agent goes through, in order
  (Ready → Agent, Working, Tests, Review, Approved, Merged), each with its
  usual time for the period (the time per time it started, so a step that
  rarely happens doesn't look slow). Each step links to **Where the time
  went**. The step with the most waiting is marked **Slowest**, and under
  the strip one line says so with the top suggestion that reads that step,
  or "Nothing to change here yet." A last line gives the totals: merged, and
  the usual and 1-in-10 slowest time from opened to merged. Like the rest of
  the page it is drawn from saved numbers, so it shows at once. With fewer
  than 5 pull requests from agents it isn't shown and "Not enough yet"
  stands. Deploys, CI runs per merged pull request and the time spent
  waiting for a test machine join the strip when Mergepace has recorded
  them.
- **Flow suggestions from saved numbers**: two suggestions read the daily
  flow numbers Mergepace saves for the repository (no new call to GitHub):
  waits behind another pull request in the same folder, and test runs that
  waited for a test machine. They count only the days of the period. With
  nothing saved, or when the saved numbers can't be read, they don't show
  and the page has no error. The other flow suggestions (catching up with
  main, the merge train that never forms, a test run on main per merge, a
  full open pull request limit) need numbers Mergepace doesn't save yet and
  don't show.
- **What Mergepace learned**: drawn from
  saved trials only (it never waits on GitHub). Where the AI helper is set to *Yes, and try others*, each trial is one sentence,
  newest first, 10 at first and **Show more** for the rest:
  - *Trying*: "Reviewers at once: 2 or 3. Day 5 of 14." with **Stop**, which
    ends the trial and keeps the saved value.
  - *Kept*: "3 reviewers at once instead of 2." with the wait on each side
    and **Undo**. For a number (reviewers at once, most agents at once, open
    pull requests per folder), Undo puts the old value back. For text added
    to what builders are told, it takes out only that text and leaves
    everything an admin wrote. Undo works only if nobody changed the
    setting or the text since; if someone did, it changes nothing and says so, and you change it on **Merging** or **Agents**.
  - *Dropped* and *Stopped*: why, and "Not tried again before [date]". A
    trial with too little work says how many more days or tasks it needed.
  - *Undone*: the old value or text is back and isn't tried again for 90 days. **Settings › What changed here** shows the undo.

  **Stop** and **Undo** are for the people who may change the repository's
  settings; others see who can. With nothing learned yet, or *Try changes*
  not picked, the panel says in one sentence what to do next.
- **What to change**: suggestions for the
  repository's settings, problems first, each shown once. The first 3 are open; the rest are under **More
  suggestions**. Each says what it was made from and has a short reason
  under **Why this?** and one link: **Open the setting** for a page of
  Mergepace's, or the page on GitHub or in the docs. Suggestions this
  server has no page for yet are folded under **Suggestions not available
  here**. Mergepace makes a suggested change by itself only when it is
  never looser and costs nothing (a file that several pull requests keep
  changing becomes "one pull request at a time", a task others wait on is
  handed out first): it shows at the top of the fold as "Mergepace did this on [day]:
  …" with **Undo** for 7 days, then as **Already on**. Undo, for those who
  may change the repository's settings, puts the setting back as it was,
  and Mergepace doesn't make that change here again for 30 days. To stop
  these changes, set `suggestions.apply` to `ask` in `.mergepace.yml`
  ([settings file](../reference/settings-file.md#suggestions)), or have an
  admin set it with the settings API for your repository. Six of the
  suggestions look at how waits feed each other: pull requests that keep
  catching up with main and running the tests again (the merge train),
  pull requests waiting behind another one in the same folder, a merge
  train that is on but never forms (with the reason Mergepace recorded),
  test runs that wait 10 minutes or more for a test machine (replaced
  runs are named when they are a fifth or more), merges that
  each ran the tests on main or deployed on their own, and an open pull
  request limit that stays full while tasks are ready. Two more look at
  work that costs more than it should: five or more open tasks that are
  the same mechanical change (file splits, moves or renames) in one
  folder, and 20 or more agent starts in a day that found no
  task, named by what the start was for and why it found nothing. Both come
  from what Mergepace already saved (the open tasks from the Report's last
  read of the queue, the starts from its saved events), so the Report never
  waits for GitHub to show them. Each
  names its numbers and one page to change them.
- **Make one task**: on the suggestion about many tasks that are the same
  mechanical change, people with write access get **Make one task**. It
  opens a page with the new task as Mergepace would write it (a title,
  the old tasks' Paths joined, their Done when lines) and the old tasks,
  each ticked: untick any you want to keep. Nothing changes until you
  press **Make the task**; **Back** changes nothing. The new task goes
  where the old ones are: a GitHub issue with your task label when they
  are issues and Mergepace can write issues on this server, otherwise a
  task on Mergepace's own list (the page says which, and says so if this
  repository doesn't hand out tasks from that list yet). The old tasks
  close as "Joined into" the new one: own tasks at once, issues with a
  comment. Any Mergepace can't close is set aside, so no agent gets it,
  and **Needs you** lists them: "Close these 5 issues on GitHub: they're
  joined into #81." The Report then shows "Made #81 from 5 tasks" with
  **Undo** for 7 days: Undo closes the new task and opens the old ones
  again (issues get a comment). Every other
  link only opens the page where you can make the change. It says
  "Nothing to change right now" when there is nothing you can change here
  (Mergepace checks again every 15 minutes), and "Not enough yet" until the
  repository has at least 5 pull requests from agents in the period.
- **Numbers**: the six headline numbers for the period, the same ones
  **Last 7 days** on Today and the Monday digest show, worked out by the same
  function from the same saved rows, so the same days give the same values
  everywhere. Each shows the period and the days before it ("vs. the 7 days
  before"), and **See the part** opens the part of the Report that explains
  it. An arrow and "better" or "worse" show only when the change is at
  least 20% and both periods have at least 5 finished pull requests from
  agents; under 5, the numbers read "Too few yet (N)", and the Report's own
  lines "Too few yet (N of M pull requests)", of all that merged. Without saved days
  (no database, or nothing counted yet) the tiles wait and the page says so.
  - **Merged a day**: pull requests from agents merged in the period,
    divided by its days, with the count under it, and how many closed
    without merging. It counts every change an agent worked on, whoever
    opened it. Opens the numbers.
  - **From start to merged**: the middle time from when a task was ready to
    the merge, and what 1 in 10 took over. Opens **Where the time went**.
  - **Merged without a fix**: the share merged with no changes asked and no
    failed commit. Opens **What to change**.
  - **Runs that did nothing**: runs that did nothing, or ended without saying
    anything, out of all runs. A pull request that closed without merging
    isn't one. Opens **Wasted work**.
  - **Main was working**: the share of the period main's tests passed, with the
    number of breaks. Opens **Tests on main**.
  - **Biggest wait, finished changes**: where waiting went most, in a sentence. Opens the
    suggestion at the top.
- **More lines**, one line each under the numbers, with **Why** for how it
  is counted:
  - **Undone within 7 days**: merged pull requests from agents that a revert
    undid within 7 days (Mergepace's own reverts, and merged pull requests
    that revert one). A bad merge that got past tests and review.
  - **Waited for a person to approve**: the share of merged pull requests from agents that
    waited for people to approve, or had a commit or review from someone
    who isn't an agent.
  - **Agents busy**: how many agents were working on average, against
    **Most agents at once**, with the free tasks left at the end. Low,
    with free tasks left: your agents aren't being started often enough.
    High, with no tasks left: you're running out of tasks.
  - **Test minutes per merged pull request**: the minutes the tests ran (stopped runs
    included) divided by pull requests merged. Shown only where test minutes
    are known.
  - **Usage of a merged pull request**, by size of task. A number shows only when at
    least 70% of the period's runs reported usage; otherwise the line says
    how many runs report and offers the setup button.
- **Where the time went** has, above its table, **From start to merged** (from
  the task's start) beside **Open to merged** (from when the pull request
  opened), so you can tell waiting before the pull request from waiting
  after it. **Open to merged** counts the merged pull requests from agents
  of the period, with what 1 in 10 took over. Hours when nothing could merge don't
  count: time while everything was paused, and while Mergepace held merges
  after a bad merge (the same time that sets how many agents Mergepace
  starts, `merge_hours`). **Reviews** are in the **Agents** table, and test
  runs stopped by a newer push in **Wasted work**.
- **How fresh the Report is**: opening a Report shows the last one saved
  at once. If it is over an hour old, Mergepace reads GitHub again behind it
  and the page updates when that finishes. The 3- and 7-day Reports are also
  read again, at most once an hour, after a pull request merges in the
  repository, but only if someone opened them in the last 7 days. A Report
  nobody has opened for 7 days isn't read until someone does. CI results and
  reviews don't read it.
- **Parts**: each is a closed fold in its row's panel. The line next to its name carries
  its one number; open it to see the rest. The **Agents** table, **Usage**
  and **Flaky tests** are here too. **Usage** shows its total beside the
  name ("not known" when no agent reports usage), and **Flaky tests** shows
  how many tests were flaky. When CI's check output names no failing test,
  Mergepace reads the end of the failed job's log once and names the tests
  it finds there (Go, pytest and jest failures), so the list says the test
  and its file, not only the job; if the log can't be read, the job is
  listed ("matched by job only"). Tests named only from a log are never
  quarantined. **Quarantined tests** shows only when some
  test is quarantined: each one with its flaky test issue (a link) and how
  often it failed in the period you picked. Mergepace keeps the failed test
  runs for a week, so 14 and 30 days show the last 7.
  **Time the default branch was broken** shows only when main's tests failed in the period: how
  many times, how many passed on a re-run (flaky), the usual time until
  they passed again, each time with why it passed again (fixed by a pull
  request, passed on a re-run, or Mergepace reverted the merge), and the
  red time of each day. It comes from what Mergepace already saved, so it
  shows at once. Each day runs midnight to midnight UTC.
  **Errors from your app** shows only when an error task was fixed, came
  back or waited for another's fix in the period: how many errors were
  fixed and stayed quiet, the usual time from first seen to fixed, how
  many came back after a fix, and how often a task that waited for
  another's fix saw its own error stay quiet. It comes from what Mergepace
  saved, so it shows at once.
- **Download**: **Download (JSON)** gives the same numbers as a file, for
  the period you picked. While the numbers or the changed files are still
  being read, the page says so ("30 days: reading from GitHub · About a
  minute the first time. This page updates by itself.") and the button is
  off; it turns on by itself when they're in. Asked for from a script before
  then, `report.json` answers `202` with `{"status":"reading"}` and a
  `Retry-After` header (in seconds), and starts the read if none runs: ask
  again after that many seconds to get the file.

The parts, one by one:

- **Where the time went**: how long pull requests waited, split into
  parts (the part that took longest is in bold), with the slowest pull
  requests below. Until the first pull request from an agent has been
  counted, it says counting starts now (the first numbers show within 15
  minutes). If Mergepace's check isn't on, it says so and links to Setup,
  because the waits after a pull request opens need it.
- **Wasted work**: runs that did nothing ("3 of 4": the runs that checked
  in and did nothing and the starts that never checked in, counted as the
  **Agents** table counts them), tasks given back, agent starts that found
  no task (the agent's first ask for work got none), test runs stopped by a
  newer push, pull requests redone, pull requests closed without merging
  (with the time on them) and merges that broke main (a merge
  followed by failing tests on main, with how long main failed after them;
  time several merges share is counted once, and What to change and
  Today's This week say the same numbers). This is the one time Mergepace
  gives for how long main's tests failed: Today says it once, on **This
  week**'s "merges broke the tests on main" tile. Red on Today is only for
  main failing now (its top card), never for failing time that is over.
  Before the first day is counted, it says counting starts now and the
  numbers show from tomorrow.
- **Usage**: how many tokens agents used in the period, from the agents'
  own reports: usage in all, on work thrown away, and runs whose usage isn't known
  (agents that don't report it). Each number says what it covers ("from
  52 of 60 runs"); a run or pull request that didn't report is "not
  known", never 0. Below them, **Light, standard and strong agents
  compared** shows, for each kind of agent, the tasks taken, pull requests
  merged, review rounds, usage per merged pull request and usual time to
  merge. Until an agent reports its usage, the section says so and links
  to Setup, where **Set up usage reports** shows how. With sign-in on,
  a private repository's usage shows to anyone who can see the
  repository, and a public one's only to people with write access; others
  see "Usage is shown to people with write access." At the end of the section,
  **Agent starts Mergepace held back** counts, for the period, the agent starts
  held back (by reason, such as the usage budget or a pause), the times an
  agent was sent to other work because another agent was changing the same
  files, the runs stopped at the run limit, and the tasks set aside after
  too many rounds of review. They are counts only, never tokens or money.
  A line shows only when it is above 0 (tasks set aside appears once
  Mergepace records it), and when all are 0 the section says "Nothing
  prevented this period." If the counts can't be read, the section is left
  out.
- **Mergepace fixed by itself** counts, for the period, the stalls
  Mergepace noticed and fixed without anyone's help: an agent started
  because tasks were ready and nobody was working, a merge checked again
  for a pull request that was green and approved, and a merge stop ended
  after main was green again. Its title says the total ("3 this week"),
  with one line for each kind. It happens now and then; if the same line
  shows every day, something keeps stalling, so report it as a bug. A
  failing agent pull request that no agent is coming to fix shows on Today
  under Needs you as "No fixer is coming for #N", with what to do.
- **Agents**: one row for each agent that worked in the period: tasks
  taken and given back, pull requests opened and merged, how long its
  pull requests usually took to merge, rounds of changes asked, runs and
  how many did nothing, reviews made, and its usage (the total, then per
  merged pull request or per review; shown to the same people as the Usage
  section). Rows are kept by the agent's name, so one agent started many
  times is one row. People's accounts are listed apart, and reviews made on
  GitHub are shown by account, not by agent. The numbers come from what
  Mergepace saved about each agent, for the period you picked, and are
  worked out again every 15 minutes.
- **Tests on main**: whether tests passed on the default branch each day,
  with how long they failed in all. It marks a day red from Mergepace's
  own numbers, the same time main's tests failed that the other parts
  show. A day Mergepace has no numbers for (before it started counting) is
  read from the code host's test runs on the default branch instead (any
  workflow, from a failed run to the next passing one). The "Failing:" line
  lists those runs.
- **Files changed by several pull requests**: how many times two pull
  requests from agents open at the same time changed a same file
  (generated files, such as lock files, included), and the files that
  stand out: a file shows when 4 or more of them changed it, or when the
  settings mark it as a file many tasks touch. When the count is above 0
  but no file stands out, it says so; "No file was changed by several pull
  requests at the same time" shows only when the count is 0.
- **Everything that happened**: a list of what happened in the period.
  Filter it with **Everything**, **Merged**, **Problems**, **Reviews**,
  **Tasks taken** or **Changes and actions**. **Changes and actions** lists
  every merge and revert, setting and rule change, mode change, pause,
  access key made or cancelled, and launcher change. If you may change the
  repository's rules, each setting change ends with **Change back**, which
  opens Settings › What changed here, where **Restore** shows what gets looser
  before it puts the old value back. Press **Show older** for earlier
  entries; they keep the filter. **Changes and actions** ignores the
  period: it goes back 400 days, 50 entries at a time, so a change from
  months ago is still there to find (and to change back).
- **A read that didn't finish**: the red box names the cause Mergepace
  knows. The hourly limit is named only when GitHub said it was reached,
  with the time it resets. A short-term limit (too many calls at once) says
  to try again in a few minutes. A read that ran past 10 minutes says so.
  When the cause isn't known, it says that and doesn't guess. **Try again**
  starts a new read. A read whose server restarted starts again by itself.
- **GitHub calls**: how many calls Mergepace made to GitHub this hour for
  the repository's installation (every copy of the server added up),
  against GitHub's limit, and how many are left until it resets, in your
  own time. **Main callers** names what made them (merge checks, pages,
  the dispatcher, the report, GitHub events, agents and so on; the five
  biggest, the rest as "everything else"), then how many were answered
  from the cache, which GitHub doesn't count. The last line is the busiest
  hour of the last 24 hours, with what made most of its calls, so you can
  see the limit coming before it's used up. It shows while the Report is
  still reading, and when a read stopped on the limit. Mergepace reads its
  own counts for this and makes no call to GitHub. Before any call was
  counted it says so; without a database it shows this server's calls
  this hour only, and says the last 24 hours need one.
  When pages read the repository with signed-in people's own GitHub
  sign-in, a line of its own says how many calls that took this hour (this
  server copy's): they count against each person's own limit, not the
  installation's, so they aren't in the hour's total.
  When 70% of the hour's limit is used, admins also see an item under
  Today › Needs you with the calls used, what made most of them and when
  the limit resets; **See GitHub calls** opens this card. It goes away when
  the hour resets.


When the period covers days from before counting began, or has only a few
pull requests from agents, a note above the sections says so: the numbers
are right, just not yet very useful. Without a database, **What to change**,
**Where the time went** and **Wasted work** give way to a note saying so.

On a phone, wide tables scroll sideways inside their own section; the page
itself doesn't. Every fold opens and closes with the keyboard and without
script.

Next: [Troubleshooting](../troubleshooting.md), or back to
[Concepts](../concepts.md).

## New tasks

**New tasks** says how many of the tasks that were first listed as ready in
the period passed Mergepace's task check on the first try, for example "3 of 5
new tasks passed the check on the first try (the 7 days before: 1 of 2 new
tasks)."

- With 20 or more new tasks it also shows a percentage. With fewer it shows
  the count only, since a percentage of a few tasks says little.
- A task the check couldn't run for yet (for example, Mergepace had no list of
  the repository's files), and a task listed before Mergepace saved this
  result, aren't counted.
- It counts from what Mergepace saved when each task was first listed. It
  asks the code host nothing, so it shows at once.
- The card is left out until a new task has a saved result.

## How All repositories is grouped

With repositories from one organization, **All repositories** is one plain
list. With repositories from two or more, each organization has its own group
under its name. **New group** stays above the list either way.

## The numbers line on All repositories

Under each group on **All repositories**, one line sums the last 7 days:
"2 repositories · 31 merged · 140 days of waiting in total · biggest wait:
tasks waiting for an agent · about 9.1M tokens · 3 suggestions".

- Waits up to 48 hours show in minutes or hours; longer ones show in whole
  days, rounded.
- The biggest wait names what waited, such as "pull requests waiting for
  tests" or "tasks waiting for an agent".
- **Usage not known** shows only when no agent or launcher reported usage
  for those repositories in the period. Otherwise the line shows the usage.
- A group that holds a repository with anything in **Needs you** is open,
  and its heading shows that count (for example "3 need you") instead of
  "All good".

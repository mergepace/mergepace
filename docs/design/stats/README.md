# Where the time goes, and what to change (design, 2026-10-31)

Owner request (owner, 2026-10-31): "I would like us to be able to optimize things."

> **Amended 2026-11-07** (docs/design/hosts): no "Not in a project"; an organization's "By project" groups count only that organization's repositories; project totals count each repository once and only what the viewer can read.

> **Amended 2026-12-18** (owner): the headline numbers on Today, the Report, the organization page and the digest are replaced. See "Headline numbers (amendment, 2026-12-18)" before "Questions". Where this file says otherwise, that section wins.

## Problem

The owner runs coding agents (builders and reviewers) on several repositories through Mergepace. He can see that work lands, but not where the time between "a task is ready" and "its pull request merged" goes, nor which agent runs were paid for and did nothing. So he can't tell what to change: start the reviewer more often, run fewer builders, split a file, make tests faster, loosen a rule.

Mergepace already sees most steps (tasks taken, pull requests, test results, merge decisions, starts). This design records the missing ones and turns them into:

1. **Where the time goes**, per pull request, summed per repository, per project and across all repositories.
2. **Wasted work**: runs that did nothing, tasks taken that ended without a pull request, test runs stopped by a newer push, pull requests redone, merges that broke main.
3. **Per agent** numbers, by stable agent name.
4. **Suggestions**: fixed rules over those numbers, each with its numbers and a link to the place to change it.

## Who has it

- The owner of a few repositories with several agents each (today: the maintainer's own repositories).
- Later: a team lead with many repositories grouped into projects ("Mobile app", "Client X"), who wants the biggest problem first.

## In and out of scope

In:
- Exact definitions of each wait and each kind of waste, from recorded events.
- The suggestion rules, their thresholds, sentences and links.
- Storage: what is kept, for how long, computed in the background.
- The Org page ("Your repositories") and the Report page.

Out:
- Changing anything on its own, except what the amendment "Suggestions that act" (2026-11-07) allows: changes that are never looser and cost nothing, applied with a notice and Undo. Everything else stays a sentence, its numbers and one action a person takes.
- AI on Mergepace's side. Every number and every suggestion comes from fixed rules over recorded facts (AGENTS.md).
- Money. Runs and test minutes are counted, not dollars (as in the launch design). Usage in tokens, and an agent's own cost estimate when it reports one, are in the usage amendment (docs/design/usage/README.md).
- Reading code, diffs, titles, issue text or review comments (beyond the one "Review on <commit>: …" line Mergepace already reads).
- Thresholds people can change (see the questions).
- Back-filling waits from before Mergepace was installed (see the questions).

Success measure: on this repository, after one week, the Report names the biggest wait and at least one suggestion whose numbers the owner agrees with; and the per-agent table shows the same merged count as the code host for the same days.

## Prerequisites

- **Projects** (docs/design/projects/README.md, PR #71) for grouping by project. Until it lands, the Org page shows every repository under "Not in a project".
- The stable agent name (#68), the `next_task` reasons (#62), launcher starts and call-ins (#42, #59), the dispatcher's runner and its wiring (#58, #61) for "starts held back", the stored 7-day report (#48), UI work item 12's "tests pass on main again" event. Steps that need one of these say so in the build order; the others don't wait.

## Words on screen

The screens follow docs/design/ui/README.md "Rules that apply everywhere". In particular:

| In the code | On screen |
| --- | --- |
| claim | task taken |
| CI, check runs | tests, test runs |
| token | access key |
| start (launcher) | run started by Mergepace |
| pace target | agents at the same time |
| runner minutes | minutes the tests ran |
| UTC day | "days run midnight to midnight, universal time (UTC)" |
| phase | (not shown; each part has its own name below) |

## Where a pull request's time goes

Each agent pull request's life, from the moment its task is ready to the moment it merges or closes, is split into parts. At any moment it is in exactly one part, so the parts add up to the whole time with no gap and no overlap.

### Parts

| Part | On screen | Starts | Ends |
| --- | --- | --- | --- |
| `agent` | Waiting for an agent | the task's start (below), or a `claim_released`/`claim_expired` on it (the task is free again), or the end of a `free_task` | `claim_granted`, or a `task_held` |
| `free_task` | Waiting for a free task | each `task_held` for its task (another pull request changes its files, or an "After:" task isn't done) | the blocker merges, closes or is done (then `agent`), or `claim_granted` |
| `working` | Agent working | `claim_granted` for its task; also `pr_phase draft` | `pr_opened` (or the next `pr_phase` after a draft); a `claim_released` or `claim_expired` before any pull request (then `agent`) |
| `tests` | Waiting for tests | `pr_opened`, `pr_pushed`, `pr_reopened`, or `pr_phase tests` | the next `pr_phase` that isn't `tests` |
| `fix_tests` | Fixing failed tests | `pr_phase tests_failed` | the next `pr_phase` (normally after a new commit) |
| `fix_review` | Fixing after changes were asked | `pr_phase changes_asked` | the next `pr_phase` |
| `review_agent` | Waiting for the reviewer agent | `pr_phase review_agent` | the next `pr_phase` |
| `review_people` | Waiting for people to approve | `pr_phase review_people` | the next `pr_phase` |
| `merge` | Approved, waiting to be merged | `pr_phase ready` | `pr_merged`, or the next `pr_phase` |
| `held` | Held by the rules | `pr_phase held` or `pr_phase no_tests` | the next `pr_phase` |
| `unknown` | Not known (Mergepace's check isn't running here) | `pr_opened` in a repository where the merge check is off | the end |

`unknown` isn't waiting: it isn't added to "waiting in all", it can't be the biggest time sink, and it is shown on its own line under the parts ("Not known: [15.4 h] after pull requests opened").

**The task's start** is its `task_seen` event, or, for a task whose earlier pull request was closed without merging, that `pr_closed`. So a redone task's time before its new pull request is counted once, for the new pull request, and never again for the old one. If an agent still holds the task when the old pull request closes, the new timeline starts in `working`, not `agent`.

`task_seen` can be late: the router's ready list is read only when an agent asks for work or a page shows "Up next" (with a one-minute cache), and the worker records `task_seen` from that list. When nobody asks for a while, "Waiting for an agent" is undercounted by that time. Reading the list on the worker's tick for that reason alone isn't worth the code host reads.

Rules for the split:
- Events are ordered by time, then by their database ID (`(at, id)`), so two events with the same time keep the order they were saved in. With two server copies, clocks may differ by a little; the ordering and the next rule absorb it.
- Parts before the pull request (`agent`, `free_task`, `working`) are clamped to end at `pr_opened` at the latest. A part whose end comes before its start counts 0, never negative.
- Repeated `pr_phase` events with the same phase are one part (a restart, or two server copies, recording the same phase changes nothing), **unless a `pr_pushed` or `pr_reopened` came between them**: a push or a reopen starts a `tests` part, and the next `pr_phase` ends it whatever its phase, even the one before the push (for example a draft, or a repository with no tests).
- `working` is work, not waiting. It's shown but never counted as "waiting", and no suggestion targets it.
- The pull request's task is the one its text names (`pr_opened`'s Task, the closing-reference grammar in docs/design/tasks). With no task, the timeline starts at `pr_opened`.
- **Closed and reopened.** From `pr_closed` to `pr_reopened` the pull request is closed: that time is in no part. After `pr_reopened` it is in `tests` until the next `pr_phase`. A reopened pull request counts once in "pull requests redone" (as reopened); its outcome is what happened last (`merged`, `closed` or `open`), and only a pull request whose last outcome is `closed` counts in "time on pull requests closed without merging".
- An open pull request's last part runs up to the time the numbers were computed.
- People's own pull requests (`pr_opened` Detail starts with `person`) are left out of the parts, the per-agent table and the suggestions; the Report counts them in one line ("By people: N merged"). See the questions.

### The phase of an open pull request

`stats.Phase(facts mergerule.Facts, decision)` is a pure function over the facts and the decision Mergepace already makes for a pull request (`prFacts` and `decideMerge` in internal/web/merge.go). Checked in this order:

1. `draft`: the pull request is a draft (counts as `working`).
2. `tests`: tests on the newest commit are running, or none have reported **and the repository has had test results on a pull request in the last 30 days**.
3. `no_tests`: none have reported and the repository has had no test results in 30 days (counts as `held`; Setup's "Tests run on pull requests" row says why nothing merges).
4. `tests_failed`: tests on the newest commit failed.
5. `changes_asked`: `facts.ChangesAsked` (below).
6. `ready`: the decision allows merging.
7. `review_agent`: the outcome needs a reviewer agent and it hasn't approved this commit.
8. `review_people`: the outcome needs people and not enough have approved.
9. `held`: anything else (for example "Nobody merges it" from a label line).

**"Changes asked"** is a new field in `mergerule.Facts`, filled in `prFacts`. Today `prFacts` keeps only approvals and drops reviews asking for changes. It becomes true when either:
- the latest review (not a plain comment) of some reviewer counted today (a person who can approve, or a trusted reviewer account) asks for changes **on the newest commit**;
- or a comment from **any account with write access, the pull request's author included**, has the line "Review on <newest commit>: Request changes", read like today's "…: Approve" line (`hasLine`, unedited comments only). The author counts here because agents and the reviewer often share the owner's account; asking for changes can only hold work back, never let it merge.

Which one counts (as built, #164):
- For comments, only the **newest** verdict line on the newest commit from an account with write access decides: "…: Request changes" asks, a newer "…: Approve" from any such account means nobody asks. An **edited** newest verdict asks for nothing (an edit proves nothing about its author).
- A review asking for changes stops counting once the same account writes an unedited "Review on <newest commit>: Approve" comment after it.
- When the comments can't be read (an error, or the stats' own short deadline runs out) or the list is full (the comment cap), nobody counts as asking, reviews included. The same holds for a reviewer whose permission lookup fails or is past the cap: that reviewer asks for nothing, and the others are still checked. For verdict comments, a lookup that fails stops the comment check: nobody counts as asking through comments.

These reads run last, under their own short deadline (about 5 s), so a read for the stats never fails the decision and slows the check by at most about 5 s (their deadline).

A new commit clears it, because both are tied to the commit. **`Decide` never reads `ChangesAsked`**: it is for the stats only, so it can't change who may merge.

**The deciding line.** `pr_phase` also records which line decided: its number and its kind: `default` ("Anything else", question 2), `risky` (a line with `touches`), `alert` (a line with `alerts`), `tests` (a line with `ci`) or `other`.

**When the phase is recorded.** As a `pr_phase` event when the phase (or the deciding line) changes for that pull request, **or when its head changed since the last one recorded**, from:
- every merge rules check run (`runCheck`), right after the decision and before posting;
- every `can_merge` answer (API, CLI, MCP).

The remembered last phase of a pull request is forgotten on `pr_pushed` and `pr_reopened`, so the first decision after a push or a reopen is always recorded, even with the same phase as before. That closes the `tests` part the push started.

The check doesn't run where it is off (`checksOn` false, or GitHub refused it: `offFor`). There, phases come only from `can_merge`, which agents ask after tests finish, so `tests` would be missed. So, for a repository where the check is off, every agent pull request's time after `pr_opened` is `unknown`, the Report says "Wait times after a pull request opens need Mergepace's check. Turn it on in Setup.", and the suggestions that read those parts (2 to 7) aren't shown for it.

### Sums and averages

- **Time in a part** for a repository and a day: the sum of every agent pull request's time in that part on that day; a part that crosses midnight is split between the days.
- **Times a part started** for a day: how many parts of that kind started that day. A pull request that waits for the reviewer twice counts twice.
- **Average wait in a part** (on screen: "Average each time"): time in that part divided by the times it started. Both add up across days, repositories and projects, so the average is right for any period and any group.
- **Pull requests**: counts of distinct pull requests come from `stats_pulls` (one repository); flags per pull request (reviewed, changes asked, commits, failed commits) are counted on the day the pull request ended, so they add up across days without counting one twice.
- **Usual time to merge**: for one repository, the median of `pr_opened` to `pr_merged` for agent pull requests merged in the period, from `stats_pulls`. For a project or all repositories, it is read from summed histograms (below) and shown as "about N".
- **Waiting** in total is the sum of every part except `working`.
- **The biggest time sink** is the part with the most time in the period, among the waiting parts.
- Per project and across repositories, times and counts are sums of the repositories' numbers, only over repositories the person can see, and averages are recomputed from those sums (never an average of averages). A project is an owner-made group of repositories (docs/design/projects/README.md); a repository is in at most one project; those in none are shown under "Not in a project".

## Wasted work

Counted per repository and day, and per agent.

| Count | On screen | Exact definition |
| --- | --- | --- |
| `runs_idle` | Runs that did nothing | A run (below) that called Mergepace but did nothing (below). |
| `runs_silent` | Runs that never checked in | A start with no call-in within 10 minutes (launch design, "A start counts as working"). |
| `tasks_no_pr` | Tasks taken that ended without a pull request | A `claim_released` or `claim_expired` with no `pr_opened` naming that task between the `claim_granted` and the end. Split into "given back" and "ran out of time". A claim ended by a takeover (the same owner's other session took it, `claim_released` with Detail `takeover`) isn't counted. |
| `tests_stopped` | Test runs stopped by a newer push | A `tests_cancelled` event on a pull request, with the minutes the tests ran (from the run's own start and end times in the event). |
| `prs_redone` | Pull requests redone | A `pr_closed` (not merged) whose task gets a new `pr_opened` within 7 days; plus every `pr_reopened`. |
| `prs_closed` | Pull requests closed without merging | Pull requests whose last outcome is `closed`. A line of its own: not a run that did nothing, so never part of "wasted" (owner, 2026-12-28, #1576). |
| `time_thrown` | Time on them (on the same line) | All parts of pull requests whose last outcome is `closed`. |
| `main_breaks` | Merges that broke main | A `main_red` event whose PR is set: the first failing commit on main is that pull request's merge commit. Its time is until the next `main_green`. |

### Runs

- **Started by Mergepace** (a launcher start, docs/design/launch): a run is the start plus every event whose agent name ends with its start ID (#59 `StartIDFromAgent`) **within 3 hours of the start** (the builder loop's limit).
- **Not started by Mergepace** (scheduled tasks on a timer, `mergepace work` while it only polls, a person's session; amended 2026-11-03: a worker started through a wait is a start, see docs/design/launch "Fewer steps to start agents"): a run is a **visit**: the agent's calls to Mergepace, from every event carrying its name (`task_asked`, `can_merge`, `approved`, `claim_granted`, `claim_released`), with no gap of 30 minutes or more.
- **Did nothing:**
  - a builder run with no `claim_granted`;
  - a reviewer run with no `approved` and no `can_merge` carrying its name, and, for a start made for one pull request (`Start.PR`), no `review` on that pull request within the run's 3 hours. Reviews made on the code host carry no start ID, so this is the only way they count for a run. A reviewer visit that isn't a start is never counted as "did nothing" from code host reviews alone: it is "did nothing" only when it made no approval and asked no merge question.
- Role: a launcher's role; otherwise "reviewer" when the agent has approved through Mergepace and never took a task, else "builder".

## Per agent

Grouped by the stable agent name (#68: the name with a trailing start ID removed, trimmed, lower case), so `builder-a-s-7f3c` and `builder-a-s-91d2` are one row. Agent names and code host accounts are never mixed: pull requests with no agent name are listed apart, under their account, as "Not through Mergepace".

| Column | Definition |
| --- | --- |
| Agent | The stable name. |
| Tasks taken | `claim_granted` events, not counting takeovers by the same owner. |
| Pull requests | Agent pull requests attributed to it (below). |
| Merged | Of those, `pr_merged` in the period. |
| Changes asked, average | Average number of `changes_asked` parts per merged pull request. |
| Usual time to merge | Median `pr_opened` to `pr_merged` of its merged pull requests. |
| Runs | Runs and visits (above). |
| Did nothing | `runs_idle` + `runs_silent`, as "N of M". |
| Given back | `tasks_no_pr`. |
| Reviews | For reviewers: `approved` events made through Mergepace under its agent name. Reviews on the code host carry an account, not an agent name, so they are never added to an agent's row: they show on a line of their own under the table ("Reviews on GitHub: octo-owner 14 approved, 4 changes asked"). |

A pull request belongs to: the agent that held a task on its task when it opened (or last held it before); otherwise the first agent name that asked `can_merge` about it; otherwise, apart, the account that opened it.

## Suggestions

A suggestion is shown when its condition holds over its window. It changes nothing on its own, except the `auto` kind in "Suggestions that act" (amendment, 2026-11-07); it has one sentence, the numbers behind it, a "Why this?" line with the threshold, and at most one link. A link opens a page and saves nothing, and it is shown only when the page it opens exists on this server (otherwise the sentence stands alone).

Common rules:
- **Window:** the period chosen on the Report (3, 7, 14 or 30 days; the Org page uses 7), except where the table says "last 24 h".
- **Order:** problems first. `main_breaks` always comes first; then by "time involved" (the hours of the part the rule is about), most first; rules with no time (`idle_runs`) after those, by count. The Org page's top 3 uses the same order.
- **Safety:** no suggestion proposes looser rules for risky files or security alerts. `people_wait` counts only pull requests whose deciding line is "Anything else" (question 2), from `pr_phase`'s deciding line.
- **Per project and overall:** computed when the page is read, over the repositories the person can see, from the stored inputs below. A rule that only makes sense for one repository (one file, one agent, one blocker) is shown per repository and listed under its project. The same rule is never shown twice for the same repositories: when a project's suggestion and one of its repositories' have the same id, only the one with more time involved is shown.
- **Enough data:** each rule has a minimum sample (in its condition). The pages say "Only [3] pull requests so far" while the period has fewer than 5 ended agent pull requests, whatever the number of days.
- Numbers in brackets are filled in. Durations: "N min" under 2 hours, else "N.N h".

| # | id | Window | Shown when | Sentence | Numbers | Link |
| --- | --- | --- | --- | --- | --- | --- |
| 1 | `main_breaks` | period | at least 1 merge broke main, and main failed 30 min or more in total after those merges | Check not required: "[2] merges broke the tests on main ([1.8 h] failing in total): make Mergepace's check required, so nothing merges while its tests fail." Required: "[2] merges broke the tests on main ([1.8 h] failing) though their own tests passed: have the code host test pull requests on the newest main before they merge." | each pull request and how long main failed after it | Setup › Require the check (`#require-check`) / the code host's branch settings ↗ (from the adapter) |
| 2 | `reviewer_wait` | period | 5 or more times a pull request waited for the reviewer agent, average 30 min or more | No working reviewer launcher: "Reviews wait [40 min] on average and the reviewer runs about every [60 min]: let Mergepace start it when a pull request is ready, or run it every [30 min]." Budget used up: "Reviews wait [40 min] on average: Mergepace couldn't start the reviewer [6] times because today's start budget was used up. Raise the daily budget." Hourly limit: "Reviews wait [40 min] on average: Mergepace couldn't start the reviewer [6] times because the launcher's hourly limit was reached. Add a second reviewer launcher." Otherwise (shown as already done): "Reviews wait [40 min] on average. Mergepace starts a reviewer for each pull request waiting for review." | times, average and longest wait, the reviewer's runs and the usual gap between them | Agents › the reviewer's "Let Mergepace start it" (`#start-<agent>`) / Agents › daily budget (`#budget`) / Agents › Write the two tasks (`#two-tasks`) |
| 3 | `people_wait` | period | 3 or more times a pull request decided by "Anything else" waited for people, average 2 h or more | "Pull requests wait [3.2 h] on average for a person to approve: let a reviewer agent approve them (question 2), and keep people for risky files." | times, average and longest wait | Rules › Who may merge (`#who`) |
| 4 | `merge_wait` | period | 5 or more times an approved pull request waited, average 30 min or more | No working builder launcher: "Approved pull requests wait [45 min] before they're merged: let Mergepace start a builder to merge them." Otherwise: "Approved pull requests wait [45 min] before they're merged: tell builders to merge their ready pull requests before taking new work." | times, average and longest wait | Agents › Let Mergepace start it / Rules › What agents are told with each task (`#instructions`) |
| 5 | `tests_wait` | period | 10 or more commits got test results, the usual wait for tests is 10 min or more, and either 20% or more of test runs were stopped by a newer push, or tests are 25% or more of all waiting | Stopped often: "Tests take [12 min] and [9 of 30] runs were stopped by a newer push: add Mergepace's light first step, so replaced commits skip the slow tests. Keep your required tests reporting a result." Otherwise: "Tests are [31%] of all waiting, [18 min] per commit: run the slow ones only when their files change, or add test machines." | commits, usual and slowest test wait, runs stopped and the minutes they ran | How to add the light first step ↗ (docs/ci.md) / the code host's test runs ↗ |
| 6 | `tests_fail` | period | 10 or more commits got test results and 30% or more failed | "Tests failed on [8 of 20] commits, then took [3.1 h] to fix: tell builders to run the tests before they push." | commits, failed, fixing time | Rules › What agents are told with each task (`#instructions`) |
| 7 | `changes_asked` | period | 5 or more pull requests were reviewed and 40% or more had changes asked | "[4 of 10] pull requests needed changes after review ([2.5 h] of fixing): add what the reviewer usually asks for to what agents are told with each task." | reviewed, with changes, fixing time, rounds | Rules › What agents are told with each task (`#instructions`) |
| 8 | `idle_runs` | last 24 h | one agent had 4 or more runs and half or more did nothing | By the most common answer it got: no ready task: "[builder-b] took no task in [6 of 8] runs today: there were no ready tasks. Add more ready tasks, or pause one builder." Agents at the most allowed: "[builder-b] took no task in [6 of 8] runs today: [2] agents were already working, the most allowed. One builder is enough right now, or allow more at the same time." Files in use: "[builder-b] took no task in [6 of 8] runs today: every ready task changes files already being changed. Split those tasks." Reviewer: "The reviewer found nothing to review in [5 of 6] runs today: let Mergepace start it only when a pull request is ready." Not shown when the most common answer was "tests are failing on main" (holding back is intended then). | runs, did nothing, the answers they got | Agents › Your agents (`#yours`) / Rules › How work is handed out (`#pace`) / Agents › Let Mergepace start it |
| 9 | `file_clash` | period | a file was changed by 4 or more open pull requests at once, or 3 or more tasks waited for it | A file the package manager writes (a fixed list: `go.sum`, `package-lock.json`, `pnpm-lock.yaml`, `yarn.lock`, `Cargo.lock`, `poetry.lock`, `uv.lock`, `Gemfile.lock`, `composer.lock`, plus files the settings mark generated): "[go.sum] was changed by [4] pull requests at once: put dependency updates in one task."; when it is shown only because tasks waited (fewer than 4 pull requests at once): "[3] tasks waited for [go.sum]: put dependency updates in one task." Otherwise: "[api/openapi.yaml] was changed by [6] pull requests at once and [3] tasks waited for it: split the file, or list it on tasks' "Paths:" line so Mergepace hands them out one at a time." | pull requests at once (most and average), tasks that waited and for how long | Report › Files changed by several pull requests at once (`#hot`) |
| 10 | `waits_on_task` | period | 3 or more tasks waited on the same blocker | Blocker is a task: "[3] tasks waited on [#44] for [5.5 h] in total: get #44 done first." (Once urgent tasks exist, see the questions: "…: mark it urgent, so it's handed out first.") Blocker is a pull request: "[3] tasks waited on pull request [#44] for [5.5 h] in total: get it reviewed and merged first." | the tasks and how long each waited | the blocker on the code host ↗ |
| 11 | `tasks_dropped` | period | 3 or more tasks taken, and 25% or more ended without a pull request | Most ran out of time: "[5 of 14] tasks taken ended without a pull request; [3] ran out of time after [120 min]: make tasks smaller, or give agents longer." Otherwise: "[3 of 14] tasks taken were given back without a pull request: check those tasks are clear and small enough." (given back only; those that ran out are in the numbers) | tasks taken, given back, ran out, the tasks | Rules › How work is handed out (`#pace`) / Report › Everything that happened (`#all`) |
| 12 | `room_for_more` | period | 5 or more times a task waited for an agent, average 1 h or more, usual time to merge is at most half the "Aim to merge within" goal (`pace.target_merge_hours`, default 2 h), tests failed on main less than 5% of the time, and half or more of the "no task" answers were "the most agents are working" | "Tasks waited [2.1 h] on average for an agent while work merged in [20 min]: allow up to [3] agents at the same time." ([3] is today's most plus one.) | times, average wait, time to merge, agents at the same time | Rules › How work is handed out (`#pace`) |

Nothing to suggest: "Nothing to change right now. Mergepace checks again every 15 minutes."

Not enough data: "Not enough yet: suggestions need at least 5 pull requests from agents in a repository. So far: [3]."

Anchors: Rules `#who` and `#pace` exist; Agents `#yours` exists; Report `#hot` and `#all` exist. New anchors the screens add with their own work: Rules `#instructions` (the "What agents are told" details), Agents `#start-<agent>`, `#budget`, `#two-tasks` (launch design screens), Setup `#require-check`. Until a target exists, its link isn't shown.

### What each rule reads

Every rule reads stored numbers only, so it runs for any period and any group (repository, project, all) without the raw events.

| Rule | Reads (from `stats_daily` unless said) |
| --- | --- |
| 1 | `main_breaks`, `main_red_seconds_after_merge`, the pull requests (`stats_breaks`); whether the check is required (Setup checker) |
| 2 | `review_agent` seconds and starts, longest; reviewer runs and the sum of gaps between them; starts held back by the budget and by the hourly limit (`start_held` events with the codes `budget` and `hourly_limit`, counted as `starts_held_budget`, `starts_held_limit`); whether a reviewer launcher works |
| 3 | `review_people_default` seconds and starts, longest |
| 4 | `merge` seconds and starts, longest; whether a builder launcher works |
| 5 | `commits_with_results`, test-wait histogram, `tests` seconds, `tests_runs`, `tests_stopped`, `tests_stopped_minutes`, all waiting |
| 6 | `commits_with_results`, `commits_failed`, `fix_tests` seconds |
| 7 | `prs_reviewed`, `prs_changes_asked`, `fix_review` seconds, `changes_asked` parts |
| 8 | per agent: runs, did nothing, `task_asked` answers by code (last 24 h from `stats_runs`) |
| 9 | `stats_files` |
| 10 | `stats_blockers` |
| 11 | `tasks_taken`, `tasks_given_back`, `tasks_ran_out`, the claim length in force |
| 12 | `agent` seconds and starts, the time-to-merge histogram, `main_red_seconds`, `task_asked` answers by code, the agents setting in force |

## Screens

### Your repositories (Org.dc.html)

It ships first with today's numbers (the four totals and the table); each stats section is added when its backend step lands. Problems first, then the rest:
1. The four totals (as today).
2. **"What to change"**: the top 3 suggestions across all repositories the person can see, chosen by the order rule above (problems first, then time involved), each with its repository (and project), sentence, numbers and link, with "Top 3 of [N], problems first". Each repository's Report has all of its suggestions; each project's group shows the project's own top suggestion ("For the whole project: …").
3. **"Where the time went, last 7 days"**: the biggest time sink in one sentence ("Most waiting: the reviewer agent. 14 h across 3 repositories, 41% of all waiting."), then each waiting part with its hours and share (a bar plus the numbers as text), then "Wasted work" counts.
4. **"By project"**: one group per project and one "Not in a project" group, each collapsible (open when it has a problem). Until projects exist, the page keeps its one group under that name, and the only group on the page is open even without a problem (one click fewer); with two or more groups, the rule above applies (planner, 2026-11-14). Each group's header shows its state and totals (repositories, merged, waiting, biggest wait, suggestions). Groups, and the repositories inside each, are sorted problems first (tests failing on main, then setup to finish, then the most waiting). A group shows 10 repositories, then "Show all [N] repositories in [project]". The table gains a "Biggest wait" column. Making and changing projects is on the organization's Projects tab, and each project and organization has its own Overview (docs/design/projects/README.md, "Getting around").

States: `normal`, `no_data_yet` (just installed), `few_days` (fewer than 5 ended agent pull requests in the period), `many_repos` (40 repositories in 5 projects: groups closed except those with problems), `nothing_to_suggest`, `events_lost`, `no_database`; and the existing first-run states.

### Report (Report.dc.html)

Per repository, for the chosen period (3, 7, 14 or 30 days). It ships with today's sections; each new one is added when its backend step lands:
1. **"What to change"**: every suggestion, problems first, each with its numbers, "Why this?" and its link. Replaces "What Mergepace noticed".
2. The numbers (as today).
3. **"Where the time went"**: every part with its total, times it started, average each time and share, plus the slowest pull requests with their parts.
4. **"Wasted work"**.
5. **"Agents"**: the per-agent table, with code host accounts apart.
6. Tests on main, files, everything that happened (as today).

States: `ready`, `reading`, `failed` (as today), `no_data_yet`, `few_days`, `nothing_to_suggest`, `no_check` (wait times after opening need the check), `events_lost`, `no_database`.

## Data

### What is recorded

Today's events stay as they are, with three fixes. New event kinds in `internal/events` (same table, same 180 days):

| Kind | Fields | Recorded when | Comes from |
| --- | --- | --- | --- |
| `pr_pushed` | PR, Detail: new head commit (12 characters) | a pull request's head changes | the code host's "pull request updated" event (GitHub: `pull_request` `synchronize`) |
| `pr_phase` | PR, Detail: `<phase> <head12> <line number> <line kind>` | `stats.Phase` or the deciding line changes | Mergepace's merge decisions, from the check and from `can_merge` |
| `review` | PR, Agent: the reviewer's account, Detail: `approved` or `changes_asked`, then the head | a review is submitted (not plain comments), or a "Review on <commit>: Request changes" line is seen | the code host's review event (GitHub: `pull_request_review` `submitted`), and `prFacts`. Never the review text. |
| `tests_cancelled` | PR, Detail: run name and the minutes it ran | a test run on a pull request is cancelled | the code host's run event, with its start and end times (today dropped in `recordEvents`) |
| `task_seen` | Task | a task is first in a ready list (once per task until it's taken) | the stats worker's tick, from the router's cached ready list (no extra reads); its time is the read that first listed it |
| `task_held` | Task, Detail: `files <blocker>` or `after <blocker>` | `next_task` skips a free task because of a clash or an "After:" task, once per task and blocker | the router (`Skipped`) |
| `task_asked` | Agent (full name, with start ID), Task when given, Detail: `assigned` or the #62 `Why` code | an agent asks for a task and the answer differs from its last recorded one, or 10 min have passed since (shorter than the 30-minute visit gap) | `next_task` (API, CLI, MCP) |
| `start_held` | Agent role, PR or Task, Detail: a fixed code (`budget`, `hourly_limit`, `paused`, `watch_only`, `main_broken`, `no_launcher`, `ci_not_started`, `code_host_limit`, `review_parallel`) | the dispatcher holds back a start it would have made, once per code, role and pull request or task until that hold ends | the dispatcher's runner (#58), from `dispatch.Decide`'s `Held`, which gains a code next to each sentence (`internal/dispatch/decide.go`) |
| `main_red` / `main_green` | PR when known, Detail: commit (12 characters) | tests on main start failing / pass again (work item 12 adds `main_green`) | the code host's runs on the default branch; PR from a new `route.Source` method `PullsForCommit`, called once per `main_red` |

Fixes to today's events:
- **`can_merge` records the agent name sent.** Today the API records "" (`noteCanMerge(ans, "")` in merge.go) and MCP records the sign-in login. `can_merge` gains an optional `agent` (as `next_task` has) and records it; the login stays apart in Detail.
- **Takeovers.** `lease.TakeOver` reports the old claim "released" and the new one "granted" with `From` set, and `ClaimEvent` drops `From`. `claim_granted` records `from <old claim's agent>` in Detail, and the matching `claim_released` records `takeover`.
- **Reviews asking for changes** reach `prFacts` (`ChangesAsked`, above).

Launcher starts are read from the `launcher_starts` table (#42), with their call-in times (#59); starts held back come from `start_held` events.

Every event goes through `events.Log`, so the in-memory caps, the write batching and the 180-day deletion apply. Nothing here holds code, diffs, titles, issue or review text.

### Reads from the code host, bounded

- Changed files (for `stats_files`) come from the router's cache of files at each head (`prFiles` in internal/route), or #48's stored report: never a new read per pull request.
- `PullsForCommit` is read once per `main_red`.
- Minutes the tests ran come from the run event's own start and end times.
- Any read that's refused or rate-limited backs off like the merge check (`backoff`, `offFor`), and the day is marked `may_be_incomplete` if it never succeeds.
- Quiet repositories (no events in 24 hours, no open agent pull requests) make no reads at all.
- The 30-day numbers come from stored rows. A first install shows #48's stored 7-day report (merged, time to merge, test runs stopped, files) until the stored rows cover the period.

### What is stored for the numbers

One migration, with the next free number when it is written (#42 and #58 take the next ones). New indexes on `events` are built `CONCURRENTLY`, in a migration without a transaction (goose `NO TRANSACTION`), because the table is large.

| Table | Key | Holds | Kept |
| --- | --- | --- | --- |
| `stats_pulls` | repo, pr | task, agent (stable) or account, opened, ended, outcome (`open`, `merged`, `closed`, `unknown_end`), seconds per part, times each part started, reviewed, changes asked, commits, commits with results, failed commits, test runs stopped, redone, reopened, broke main, computed at | 90 days after it ended |
| `stats_tasks` | repo, task, round (1 for the first pull request, 2 after a redo …) | seen, first held, taken, pull request (if any), ended, outcome (`pr`, `given_back`, `ran_out`, `open`), seconds in `agent` and `free_task`, blockers | 90 days after it ended |
| `stats_daily` | repo, day (UTC date), agent (`''` for the whole repository) | seconds and times started per part (and `review_people_default`); every count in "What each rule reads"; the time-to-merge and test-wait histograms (fixed buckets: 5, 10, 15, 20, 30, 45 min, 1, 1.5, 2, 3, 4, 6, 8, 12, 24, 48 h, more); `may_be_incomplete` | 90 days |
| `stats_runs` | repo, run (start ID or agent + visit start) | agent, role, started, ended, did something, answers by code | 30 days |
| `stats_files` | repo, day, path | most open pull requests at once, pull requests, tasks that waited for it and seconds | 90 days |
| `stats_blockers` | repo, day, blocker | tasks that waited on it and seconds | 90 days |
| `stats_breaks` | repo, pr | merge commit, main failing from, to | 90 days |

New indexes on `events`: `(lower(repo), pr, at, id) WHERE pr <> 0` and `(lower(repo), task, at, id) WHERE task <> ''`, so one pull request's or task's events are read without scanning the repository.

Projects aren't stored here: a project's numbers are the sum of its repositories' rows at read time, so moving a repository between projects needs no recompute. Suggestions aren't stored either: they are computed when a page is read, from these rows, over the repositories the person can see.

### Computed in the background

A worker in `internal/stats` (sharing the timer with #48's stored 7-day report):
- Every repository with events in the last 24 hours or open agent pull requests is refreshed every 15 minutes, at an offset from a hash of its name, so they don't all run at once. Quiet repositories once a day, with no code host reads.
- A merge or a close kicks a refresh of that repository, at most once every 5 minutes.
- At most 4 repositories are computed at once per server.
- Each refresh takes a per-repository database lock (`pg_try_advisory_lock`, as the dispatcher does). If another server copy holds it, this one skips.
- A refresh reads the repository's events of the last 2 days, plus all events of the pull requests and tasks still open or ended in that time (by the new indexes). It rewrites today's and yesterday's rows and the `stats_pulls`, `stats_tasks` and `stats_runs` rows it touched, in one transaction with upserts. Days older than 2 days aren't touched again.
- **Open pull requests are reconciled** with the router's cached list of open pull requests (no extra read): a `stats_pulls` row still `open` whose pull request isn't in the list, with no `pr_merged` or `pr_closed` event, ends at the time it was noticed with outcome `unknown_end`, and that day is marked `may_be_incomplete`. Only a list **read after the pull request's last event** is used (an older list can't know about a reopen), and the check is skipped when the list holds 1,000 pull requests, the most `OpenPulls` reads (10 pages of 100), because a longer list may be cut off.
- Pages never compute from events. They show "Updated [time]".

### Restart safety

- Everything is computed from saved events, with upserts, so a restart or a second server copy recomputes the same rows.
- The remembered sets that avoid repeating `task_seen`, `task_held` and `task_asked` start empty after a restart. At most one extra event each is written, and the timeline ignores repeats.
- Days are marked `may_be_incomplete` when the event log dropped unsaved events (`Written` reports them), when the Setup checker saw webhook deliveries fail, or when a reconciliation found a pull request that ended unseen. The pages say "Some events from [day] were lost; its numbers may be low."
- Without a database there are no stats. The pages say: "Wait times and suggestions need a database. Whoever runs this server sets DATABASE_URL."

### Agnostic

- The `stats` package reads only `events.Event`, stored launcher starts and the router's caches; what it asks the code host goes through `route.Source` (`PullsForCommit`). No vendor types.
- What the code host's events mean (push, review, run cancelled) is decided in its webhook adapter, which writes the generic events above. A second code host writes the same events.
- Links to the code host (branch settings, test runs, an issue) come from the adapter.

## Privacy

- Kept: account names, agent names, branch names, file paths (in the files table and file suggestions), pull request and task numbers, times, counts.
- Never read or kept: file contents, diffs, titles, issue or task text, review comments (beyond the one "Review on <commit>: …" line, as today).
- Retention: events and agent starts are kept `retention.raw_days` days, 400 by default (PR #2526); stats rows 90 days (runs 30 days).
- A day has a `stats_daily` row when anything was counted on it (a part's time, a start, or a histogram count), not only when it has time in it.
- Old rows go by the table's "Kept" column. A break of main that is **still failing** 90 days after it started is deleted too (by when it started), and so is a run **still open** 30 days after it started (`DeleteOldStats`).
- The Org page only shows repositories the person can see (`myRepos`); a project's totals only include those repositories.

## Usage (amendment, 2026-10-31)

Owner requests (owner, 2026-10-31 21:39): "evaluate consumption and estimate consumption so we can dispatch and schedule at better rates", and "collect as much stats as possible". The full design is in [`../usage/README.md`](../usage/README.md). What it changes here:

- **Recording first.** Steps 3 to 6 below only record events; they move ahead of step 1, together with the usage note's U1 to U6, so history starts piling up before any rollup or screen exists. Step 5 also records pull request size (lines, files, commits), test-run minutes and conclusions (cancelled included) on pull requests and main, issue closes with their reason, and the "Reverts" and "Caused by" numbers (usage step U3).
- **Retention.** Raw events go from 180 to 400 days (`retention.raw_days`, 90 to 730), so rollups can be recomputed when a definition or weight changes and new metrics computed over a year of past work; `stats_pulls` gains usage and review rounds.
- **Suggestions 13 to 16** (`usage_reviews`, `tier_mismatch`, `usage_thrown`, `budget_held`) and **alerts** (usage spike, runaway run, same failure twice, too many review rounds) join the table above, with the same common rules.
- **Hold codes.** `start_held` gains `usage_budget`, `usage_pace`, `quiet_hours` and `plan_limit` (dispatcher holds). `task_held` gains `run_limit`, `review_rounds`, `too_big` and `budget` (router holds: a run told to stop, a task set aside, a big task held, a task that doesn't fit while a smaller one does).
- **Screens.** Report and Your repositories gain the usage parts listed in the usage note's "Screens" (the mockups are amended).

## Suggestions that act (amendment, 2026-11-07)

> **Amended 2026-12-23** (owner; docs/design/learning): `suggestions.apply` gains a third value, `try`, that an admin picks. Under it Mergepace may also try numbers inside a confirmed range and text added for builders, compares each with no change, and keeps only what helps. `ask` and `auto` below are unchanged; `try` is looser than both.

Owner request (owner, 2026-11-07 10:07): "how can people act on suggestions?", "should Mergepace apply some of them automatically?", answer: yes, split three ways. This replaces "It never changes anything" in "Suggestions" for the kinds below; everything else there still holds (numbers, "Why this?", order, safety, enough data).

Every suggestion is one of three kinds, fixed per rule and sentence variant in code (table below):

1. **`done`: Mergepace already does this.** Shown as "Mergepace does this: [sentence]" with the numbers since it started, never as a to-do, and not counted in "Waiting for you". Example: holding new work back while pull requests pile up, when Mergepace starts the agents.
2. **`auto`: applied by Mergepace, with a notice and Undo.** Only changes that are (a) never looser by the Rules and projects designs' "Looser:" order, (b) cost no extra starts, usage or money, (c) need no code host setting, no file change and no permission the App doesn't already use, and (d) touch no setting that steers agents (rules for agents, instructions, references, launchers, claim length). Today that is routing order only (table). Applied on the background worker's tick after the condition holds twice in a row (15 min apart), at the level the suggestion is for.
   - Audit entry and history row by "Mergepace (suggestion [id])", with the numbers. A notification to the level's admins (notifications list, digest, status issue when on): "Mergepace [did X] because [numbers]. Undo".
   - **Undo** for 7 days, by anyone who may change that setting at that level; Undo restores the previous value and the same rule isn't applied again there for 30 days (it shows as `ask` meanwhile). Undone after 7 days = an ordinary change of the setting.
   - Never over a lock: a value locked above, or a level whose admin set this setting by hand in the last 30 days, gets `ask` instead.
   - Setting `suggestions.apply`: `auto` (default) or `ask` (every `auto` becomes `ask`), per level, admin only. Neither value is looser: `auto` only makes things stricter or reorders work.
   - Shown afterwards as "Mergepace did this on [date]: [sentence]. Undo" until the window ends, then as `done`.
3. **`ask`: a person decides.** Anything looser, costing more (more agents, a bigger budget, longer runs, a stronger tier), a code host setting, or a file change. One action, never just text:
   - a setting: a button that opens the setting with the suggested value **preselected** and its preview ("Looser:" first); nothing saves until the person confirms there;
   - a file change (CI, AGENTS.md): "Open a pull request" when the App has Contents: write (the opt-in starter PR's permission, #361), going through the merge rules like any other; otherwise a link to the doc that shows the change;
   - a code host setting: a link to the exact code host page (adapter), as today.

   If the target page or permission doesn't exist on this server, the suggestion says so ("Not available on this server yet") instead of showing a dead end.

A suggestion for something Mergepace can't do yet is not shown (the replay's "Revert the commit that breaks main", until auto-revert exists).

| # | id | Kind |
| --- | --- | --- |
| 1 | `main_breaks` | `ask` (Setup › Require the check; code host branch settings) |
| 2 | `reviewer_wait` | `done` when Mergepace starts the reviewer and starts weren't held; otherwise `ask` (launcher, budget, hourly limit) |
| 3 | `people_wait` | `ask` (looser) |
| 4 | `merge_wait` | `ask` |
| 5 | `tests_wait` | `ask`: pull request adding the light first step (CI file) |
| 6 | `tests_fail` | `ask`: instructions with the line preselected |
| 7 | `changes_asked` | `ask`: instructions with the line preselected |
| 8 | `idle_runs` | `done` when Mergepace starts that agent; otherwise `ask` |
| 9 | `file_clash` | `auto`: add the file to `routing.one_at_a_time` (below); "split the file" stays `ask` (a task) |
| 10 | `waits_on_task` | `auto`: the blocker goes first in `next_task` (after fix main and fix tasks) until done, as if urgent, for 7 days |
| 11 | `tasks_dropped` | `ask` |
| 12 | `room_for_more` | `ask` (costs more) |
| 13–16 | usage | `ask` (budgets, tiers); `budget_held` as in the launch design's "Raise the limit" |
| replay | pace | `done` when the dispatcher is on; otherwise `ask` (Rules › How work is handed out) |
| replay | routing, generated file | as rule 9 |
| replay | CI wait, main's CI per batch | `ask`: pull request or doc, as rule 5 |
| replay | revert | not shown until auto-revert is built |

**`routing.one_at_a_time`** (new routing setting, up to 50 paths or globs, admin only, stricter = longer list): `next_task` doesn't hand out a task whose Paths match a listed file while an open agent pull request changes it, and `start_info` / each task tells agents "Only one pull request at a time changes [files]: if yours needs to, say so on the task and give it back". A task without Paths is unaffected.

**Replay report** (`internal/replay`, the repository page's report, in two parts: "Already on" for `Done` items and "You can change" for the rest, each shown only when it has items): its suggestions get the same `Kind`, action and link; it keeps showing on install, before stats rows exist; once the Report shows stats suggestions (#246) the replay section shows only on the install-time report.

Build: (1) kinds, actions and "not available" in `stats.Suggest` and `replay.suggest`, revert hidden, screens show the action (no auto yet); (2) `routing.one_at_a_time` setting + router + start_info line; (3) `auto` apply/notify/Undo/`suggestions.apply` on the worker (two reviewers: it changes settings); (4) "Open a pull request" for CI suggestions (after #361's permission).

## Flow suggestions (amendment, 2026-12-12)

Owner request (2026-12-12): "Mergepace should give recommendations on how to improve PR merging speed and optimization of all the flow." Rules 1 to 19 look at one wait at a time. The slowdowns measured on this repository from 28 Nov to 12 Dec came from how the waits feed each other, and no rule named them: pull requests caught up with main 3.1 times each, file-disjoint tasks in one folder merged in single file, the merge train never formed, a main run and a deploy followed most merges, the open pull request limit stayed full while 316 starts a day found no task. This amendment adds rules 20 to 27 and a "Flow" strip. Everything in "Suggestions" and "Suggestions that act" still holds: fixed rules over stored numbers, no AI on Mergepace's side, one sentence, its numbers, "Why this?", one action, problems first, no rule that loosens anything on its own.

### The Flow strip

One line at the top of the Report and of each project's and organization's Overview, under "What to change": the steps a piece of work goes through, in order, with each step's usual time (median) for the period:

**Ready → Agent → Working → Tests → Review → Approved → Merged → Live**

- `Ready → Agent` is the `agent` and `free_task` parts; `Working` is `working`; `Tests` is `tests` plus `fix_tests`, with the runner wait shown inside it ("of which [9 min] waiting for a test machine"); `Review` is `review_agent`, `review_people` and `fix_review`; `Approved` is `merge` and `held`; `Live` is `merged → deployed` (new, below), shown only where deploys are recorded.
- The slowest step (most time involved, as the order rule counts it) is marked, and the top suggestion that reads that step sits under it ("Slowest: Approved, [52 min]. [rule 21's sentence]"). With no suggestion for it: "Slowest: Approved, [52 min]. Nothing to change here yet."
- Each step links to its rows in "Where the time went". Under the strip, one line of totals: merged, median and p90 from ready to merged, CI runs per merged pull request, deploys.
- States as the Report's. With fewer than 5 ended agent pull requests the strip isn't shown (the "Not enough yet" line stands).

### Rules 20 to 27

Same columns and common rules as the table in "Suggestions". Window: the period, except where it says "last 24 h".

| # | id | Shown when | Sentence | Numbers | Action |
| --- | --- | --- | --- | --- | --- |
| 20 | `catch_up` | 10 or more merged agent pull requests, and on average 2 or more test runs each came from catching up with main (`branch_update` by Mergepace or by anyone) | Train off or not formed: "Pull requests caught up with main [3.1] times each, and each catch-up ran the tests again ([41 h] of test machine time): test approved pull requests together in the merge train." Train on and forming: "Pull requests caught up with main [3.1] times each: most catch-ups came while [internal/web] had other pull requests ahead of them; spread work across folders (rule 21)." | merged, catch-ups (by Mergepace, by others), the most on one pull request, test runs and minutes they ran | Rules › Merge train (`#train`) |
| 21 | `folder_queue` | 5 or more times an approved or tested pull request waited because another pull request in the same folder was ahead of it, average 20 min or more | "[12] pull requests waited [52 min] on average behind another one in the same folder, mostly [internal/web]: Mergepace merges one pull request per folder per test run. Keep fewer tasks open per folder." | times, average and longest wait, the folders with the most, open pull requests per folder | Rules › How work is handed out (`#pace`, the per-folder limit from #6451) |
| 22 | `train_idle` | the merge train is on (or `auto`), 3 or more times 2 or more approved pull requests waited together, and no train formed in the period | By the reason Mergepace recorded when it didn't form one (`train_skipped` code): "The merge train is on but never formed: [the code host plan doesn't allow it on private repositories]. [What to do for that reason]." Unknown reason: "The merge train is on but never formed while [8] times approved pull requests waited together. Check Setup." | times pull requests waited together, train runs, the reasons and how often | the page that fixes the reason (Setup, the code host's settings ↗), or Setup (`#train`) |
| 23 | `runner_wait` | 10 or more test runs, and test runs waited for a test machine 10 min or more on average (the queued time before the first job started) | Many runs replaced: "Test runs waited [18 min] for a free test machine, and [30%] of runs were replaced by a newer push before they finished: cancel replaced runs, so the machines test only the newest commit." Otherwise: "Test runs waited [18 min] for a free test machine ([32] queued at the busiest): add a test machine, or run fewer test jobs per pull request." | runs, average and longest wait, most queued at once, replaced runs | How to cancel replaced runs ↗ (docs/ci.md) / the code host's runner settings ↗ (adapter) |
| 24 | `main_per_merge` | 10 or more merges, and 80% or more of them got their own test run on main, or their own deploy | "[183] merges ran the tests on main [183] times and deployed [137] times: let a newer merge cancel a main run that hasn't started, and deploy at most every [30 min]." Deploy part only when main runs are already shared. | merges, main runs, main runs cancelled, deploys, test machine minutes on main How to share main runs and space deploys ↗ (docs/ci.md) |
| 25 | `open_limit_full` | the open pull request limit was reached 30% or more of the time while ready tasks waited | Approved pull requests waiting is the biggest part of open time: "The open pull request limit ([18]) was full [64%] of the time while [12] tasks were ready, and [7] of the open ones were already approved: merging them first frees room." Review is: "…[9] were waiting for review: add a reviewer." Otherwise: "…: allow more open pull requests." | share of time full, ready tasks, open ones by step | the action for the biggest step: rule 21's, Agents › reviewers, or Rules › How work is handed out (`#pace`) |
| 26 | `one_file_tasks` | 5 or more open tasks are mechanical changes of one kind in one folder (split, move or rename, from the task's title words and Paths, a fixed list in code) | "[34] tasks are file splits in [internal/web]: each costs an agent run, a review and about [3] test runs, and they queue behind each other. Do them as one task." | tasks, folder, agent runs and test runs they took so far | "Make one task" (`ask`: opens a new task with the Paths joined and the old ones listed to close; nothing saves until the person confirms) |
| 27 | `empty_starts` | last 24 h: 20 or more agent starts found no task, by start reason (`start_empty` with its rule, #6453) | By the most common reason: "[242] builder starts today found no task: they were started to [take new work] while the open pull request limit was full. Mergepace now holds those starts while it's full." (`done` once #6418 is built); for another reason: "[90] starts to [merge a ready pull request] found nothing to do: [the reason]." | starts, empty ones by reason | Agents › Your agents (`#yours`) |

What each reads, all stored (the "What each rule reads" rule holds):

| Rule | Reads |
| --- | --- |
| 20 | `branch_update` events (who made them), test runs per head, merged pull requests, the train setting and `train_formed` |
| 21 | `folder_wait` seconds and starts (new part detail below), the folder, open pull requests per folder |
| 22 | the train setting, `train_formed`, `train_skipped` with its code, times 2 or more approved pull requests waited at once |
| 23 | per test run: queued and started times (from workflow job events, #3500), replaced runs |
| 24 | merges, main test runs and their cancels, `deployed` events |
| 25 | `open_limit_full` seconds (the dispatcher's held code), ready tasks, open pull requests by phase |
| 26 | open tasks' titles and Paths (task source), the fixed list of mechanical kinds, runs and test runs per task |
| 27 | `start_empty` with its rule (`stats_runs`, last 24 h) |

New recorded facts: `folder_wait` (the merge gate's hold "another pull request in this folder is ahead", recorded as a detail of the `merge` or `tests` part with the folder, so the parts table keeps one part at a time); `train_formed` and `train_skipped` with a code; `deployed` with the merge commit (from the deploy adapter or the CI run named as the deploy); per-run queued time. Each is saved, never recomputed from the code host (Principle "Save, don't recompute").

Kinds (added to the table in "Suggestions that act"):

| # | id | Kind |
| --- | --- | --- |
| 20 | `catch_up` | `ask` (Rules › Merge train preselected on); `done` when the train is on and forming |
| 21 | `folder_queue` | `auto`: turns `routing.folders_first` on (below) when it is off; `done` while it is on; lowering the per-folder limit stays `ask` |
| 22 | `train_idle` | `ask` |
| 23 | `runner_wait` | `ask`: pull request adding "cancel replaced runs" to the CI file (as rule 5) |
| 24 | `main_per_merge` | `ask`: pull request changing the CI and deploy files (as rule 5) |
| 25 | `open_limit_full` | as the action it names; raising the limit is `ask` (costs more) |
| 26 | `one_file_tasks` | `ask` |
| 27 | `empty_starts` | `done` where Mergepace already holds that start; otherwise `ask` |

**Rule 26's "Make one task" confirm step** (owner, 2026-12-17, #6666):
- **Where:** the button opens a confirm page, `GET /r/<owner>/<repo>/report/make-task?folder=<folder>&kind=<kind>`, with the draft task: a title, the old tasks' Paths joined, their Done when lines joined, and the old tasks listed, each ticked. One button, "Make the task" (`POST` to the same address); "Back" changes nothing. Nothing saves before the POST.
- **Who:** anyone who may write tasks in this repository (write access on the code host); others see the advice text without the button.
- **Where the new task goes:** where the old ones are. Mergepace's own tasks: a new own task. Code-host issues: a new issue with the task label when the repository allows Mergepace to write issues; otherwise a new own task, and the page says so.
- **The old ones:** own tasks close as "Joined into <new>". Issues, when Mergepace may write them: a comment "Joined into #N" and closed. When it may not: Mergepace sets them aside ("joined into <new>", never handed out) and one Needs-you item lists them with links: "Close these [5] issues on GitHub: they're joined into [#N]."
- **Undo:** "Made [#N] from [5] tasks · Undo" for 7 days. Undo closes the new task (an issue gets a comment) and reopens or releases the old ones. Unticked tasks are left as they are.

**`routing.folders_first`** (owner, 2026-12-17, #6468; new routing setting, on/off, **default on**, admin only, stricter = on, same locks as `routing.one_at_a_time`): while it is on, `next_task` hands out tasks in folders with no open agent pull request first (today's `spreadFolders` order, after fix main, fix tasks and rule 10's blocker); while it is off, tasks keep their plain order. Default on keeps today's behaviour for everyone. Rule 21's `auto` kind only acts where someone switched it off: it turns it back on, with the notice, 7-day Undo and 30-day pause of "Suggestions that act"; where it is already on, rule 21 shows as `done` ("Mergepace already hands out tasks in free folders first") with its `ask` for the per-folder limit. A row on Rules › How work is handed out (`#pace`), with the "Saved: X → Y · Undo" line; switching it off is a "Looser:" change.

Order: rules 20 to 27 follow the common order rule (time involved); rule 27 has no time and sorts by count, as rule 8.

Build (one pull request each, `stats` Paths plus what each names):
1. Recorded facts: `folder_wait`, `train_formed` / `train_skipped`, `deployed`, run queued time. `internal/events`, `internal/mergequeue`, `internal/route`, `internal/stats/rollup.go`, a migration.
2. Rules 20, 21, 24, 25 in `internal/stats/suggest_flow.go` (a new file, not `suggest.go`), table-driven tests as step 13.
3. Rules 22, 23 (after #3500 and #6460), 26, 27 (after #6453).
4. Rule 21's `auto` routing order (two reviewers: it changes what agents get), in two pull requests: (a) the `routing.folders_first` setting (levels, store migration, Rules row, preview, `next_task` reads it); (b) rule 21's apply, notice and Undo on the worker, after (a).
5. The Flow strip on the Report, then on the project and organization Overviews (shared component, one template partial).

## Headline numbers (amendment, 2026-12-18)

Owner question (owner, 2026-12-18): "Are the metrics we show really useful? Can we show more or better?"

### Problem with today's numbers

- **Merged** is a count with no rate and no comparison: 40 merged says nothing without the days and last week.
- **Typical time to merge** starts at `pr_opened`, so it leaves out waiting for an agent and the agent's own work: a task that waited 6 hours for an agent and merged 20 minutes after opening shows 20 minutes.
- **Reviews** and **Test runs cancelled** are counts no one can act on. They stay in the Report's details, not in the headline.
- **Tokens per merged** reads "not known" for most repositories, because few runs report usage.
- Each page counts its own way (Needs-you counts, stats windows). A number that disagrees with another page is worse than no number.

### The headline set

Six numbers, the same on Today ("This week"), the Report (top of "Numbers"), each repository row of the organization page and the digest. Each shows this period and the one before ("vs. last week" on Today and the digest; "vs. the 7 days before" on the Report). All come from rows already stored (`stats_pulls`, `stats_daily`, `stats_runs`, main red events, `usage_daily`); none needs a new code host read.

| # | On screen | Definition | Good is |
| --- | --- | --- | --- |
| 1 | **Merged a day** | agent pull requests merged in the period ÷ days in the period, one decimal; "N merged, M closed without merging" under it | higher |
| 2 | **Ready to merged** | median and slowest 10% of the task's start (the "task's start" above) to `pr_merged`, for agent pull requests merged in the period; a pull request with no task starts at `pr_opened` and is counted the same | lower |
| 3 | **Merged first time** | share of agent pull requests merged in the period with no `changes_asked` part and no failed commit | higher |
| 4 | **Runs wasted** | (`runs_idle` + `runs_silent`) ÷ all runs; "N of M runs did nothing" under it. A pull request that closed without merging doesn't count here (amended 2026-12-28, #1576): it is said under number 1 and in "Wasted work" | lower |
| 5 | **Main green** | share of the period's time with no open `main_red`; "N breaks" under it | higher |
| 6 | **Biggest wait** | the biggest time sink in one sentence ("Waiting for the reviewer agent: 41% of waiting") with the first suggestion's one button | — |

Rules:
- **Arrows only past noise:** an arrow (up or down) and the word "better" or "worse" show only when the change is at least 20% and both periods have at least 5 ended agent pull requests; otherwise "about the same" or nothing.
- **Never a number from too little:** under 5 ended agent pull requests in a period, numbers 2–5 read "Too few yet (N)".
- **One way to say it** (#1576): a rate a day, the wasted share and "Too few yet (N)" are each worked out and rounded by one function in `internal/stats/headline.go`, which the Report's rows use too.
- **One source:** every page and the digest read the same function over the same stored rows (`stats.Headline(repo, from, to)`), so the same period shows the same six values everywhere. A page never computes a headline number itself.
- **Each number opens its part of the Report** (1 → merged list, 2 → "Where the time went", 3 → review rounds, 4 → "Wasted work", 5 → "Tests on main", 6 → the suggestion), like today's "See what to change" tiles.
- "Typical time to merge" (opened → merged) stays in the Report's details as **"Open to merged"**, next to "Ready to merged", so a team can tell waiting before the pull request from waiting after it.

### Under "More" (Report only)

Added below the headline, each one line with its numbers, from stored rows:
- **Undone within 7 days:** agent pull requests merged in the period that a revert merged within 7 days undid (Mergepace's own reverts, `autoreverts`, and any merged pull request whose title starts "Revert" and names its merge commit). A bad merge that slipped past tests and review.
- **Needed a person:** share of merged agent pull requests with a `review_people` part, or a commit or review from an account that is not an agent's.
- **Agents busy:** average agents working ÷ "Most agents at once", and free tasks left at the end of the period. Low use with free tasks left points to launchers; high use with none left points to the planner.
- **Test minutes per merged:** the period's test run minutes (stopped runs included) ÷ merged. Shown only where test minutes are known.
- **Tokens per merged** moves here from the headline, by tier, and shows a number only when at least 70% of the period's runs reported usage; otherwise "Not known: N of M runs report" with the setup button (unchanged rule from the usage amendment).

Removed from the headline: Merged (count), Reviews, Test runs cancelled, Tokens per merged. Reviews and cancelled test runs stay in the Report's details tables.

### Not doing

- No score or grade made of several numbers: each number stays one fact with its definition behind "Why".
- No numbers per person or per account beyond today's per-agent table.
- No money: tokens and minutes, not dollars (unchanged).

### Build order (this amendment)

1. `stats.Headline` and its tests (fixed rows, fixed clock, both periods, too-few, the 20% rule). Paths: `internal/stats/headline.go`, `internal/stats/headline_test.go`.
2. Today "This week" and the digest read it. Paths: `internal/web/report.go` (`weekFor`), `internal/web/templates/repo.html`, `internal/digest/**`.
3. Report "Numbers" and the organization page rows read it; "Open to merged" kept in details. Paths: `internal/web/report*.go`, `internal/web/templates/report.html`, `internal/web/org*.go`, `internal/web/templates/org.html`.
4. "More" lines: undone within 7 days, needed a person, agents busy, test minutes per merged, tokens moved. Paths: `internal/stats/more.go` and the Report files above.
5. Docs: `docs/stats.md` and the user guide pages that name the old numbers.

## Questions

- Question: days in UTC, or the owner's time zone? Proposed: UTC for storage; the Report says "Days run midnight to midnight, universal time (UTC)". A server time zone setting later if asked.
- Question: count people's own pull requests? Proposed: no; they're left out of waits, agents and suggestions, and shown as one line "By people: N merged".
- Question: back-fill waits from before install? Proposed: no; it would need many code host reads per pull request. Waits start counting at install; #48's stored report shows the first numbers at once.
- Question: "After:" dependencies aren't read today. Proposed: a separate issue adds an "After: #44, LIN-12" line to task text (like "Paths:"), parsed into `route.Task.After`; a task isn't handed out until those are done, and `task_held` records `after <ref>`. Until then, `free_task` and `waits_on_task` only count file clashes.
- Question: how is a task "marked urgent"? Proposed: the tasks design's `Priority`; for GitHub issues a second label (setting, default `agent-urgent`) sets priority 3. A separate issue; until it lands, rule 10 says "get #N done first".
- Question: a visit's 30-minute gap for agents not started by Mergepace. Proposed: fixed at 30 minutes; it matches scheduled tasks run every 30 to 60 minutes.
- Question: can people hide a suggestion? Proposed: not in v1; a suggestion goes away when its numbers drop below the threshold.
- Question: can the thresholds be changed? Proposed: not in v1; they're fixed in code and each suggestion's "Why this?" says its threshold. Settings per level later (docs/design/projects).
- Question: a reviewer agent that reviews under the owner's account on the code host can't be told from the owner. Proposed: the phase uses what the rules need (`review_agent` or `review_people`), not who reviewed, so waits stay right; only the reviewer's "Reviews" count may miss reviews made outside Mergepace.

## Build order

Backend first, each about half a day, one pull request each. The screens ship first with today's numbers (UI build order); each stats section is added to them when its step below lands. Steps that don't need launcher runs come first. **Amended 2026-10-31 (usage):** steps 3, 4, 5 and 6 come first, since they only record, together with usage steps U1 to U6 ([`../usage/README.md`](../usage/README.md)).

1. **Timeline, pure.** `stats.Timeline(events) []PullParts` with the parts table: ordering by `(at, id)`, clamping, closed and reopened, redone tasks, people's pull requests left out; fixed fixtures for each. Paths: `internal/stats/timeline.go`.
2. **Changes asked.** `mergerule.Facts.ChangesAsked`; `prFacts` keeps reviews asking for changes on the head and reads "Review on <commit>: Request changes" lines like `hasLine`. Two reviewers (merge decisions). Paths: `internal/mergerule/**`, `internal/web/merge.go`.
3. **Phase, pure, and recorded.** `stats.Phase(facts, decision)` with the deciding line; `pr_phase` from `runCheck` and from `can_merge`, recorded again after a head change (the remembered phase is forgotten on push and reopen). Paths: `internal/stats/phase.go`, `internal/web/check.go`, `internal/web/merge.go`, `internal/web/mcp.go`, `internal/events/events.go`.
4. **`can_merge` agent name and takeovers.** `can_merge` takes and records the agent name; `lease.TakeOver` reports a takeover as its own kind to `OnEvent`, so `claim_granted` records `from` and the released one `takeover`. Paths: `internal/lease/**`, `internal/web/merge.go`, `internal/web/mcp.go`, `internal/web/repo.go`, `cmd/mergepace/**`.
5. **Code host events.** `pr_pushed`, `review` and `tests_cancelled` (with minutes) from the webhook adapter; their text in the activity list. Paths: `internal/web/webhook.go`, `internal/web/repo.go`, `internal/events/events.go`.
6. **Router events.** `task_held` and `task_asked` (after #62). Paths: `internal/route/**`, `internal/web/api.go`, `internal/web/mcp.go`.
7. **Storage.** The migration (tables and the concurrent indexes), store functions, the cleanups. Second reviewer (migration). Paths: `internal/store/**`.
8. **Daily numbers.** Rollups by day per repository: parts, starts, flags on the end day, histograms, files, blockers, breaks, tasks. Paths: `internal/stats/rollup.go`.
9. **Per agent.** Rollups by stable agent name (#68), accounts apart. Paths: `internal/stats/agents.go`.
10. **Runs and visits.** Runs from starts (#42, #59), visits from every call, "did nothing", `stats_runs`. Paths: `internal/stats/runs.go`.
11. **Background worker.** Timer with offsets, kicks, 4 at once, the database lock, `task_seen` on its tick, reconciliation with the router's open list, `may_be_incomplete`; shared with #48. Paths: `internal/stats/worker.go`, `cmd/mergepace/**`.
12. **Main breaks.** `main_red` with the pull request from `PullsForCommit` (with work item 12). Paths: `internal/route/route.go`, `internal/github/**`, `internal/web/**`.
13. **Suggestion rules, part 1** (rules 1, 3, 5, 6, 7, 9, 11): `stats.Suggest(numbers, facts) []Suggestion`, table-driven tests for each rule: shown, not shown just under each threshold, each sentence variant, the order, the same rule at two levels. Paths: `internal/stats/suggest.go`.
14. **Starts held back** (after #58 and #61): `dispatch.Decide`'s `Held` gains a code per entry; the runner records `start_held` once per code, role and pull request or task until the hold ends. Paths: `internal/dispatch/**`, `internal/events/events.go`.
15. **Suggestion rules, part 2** (rules 2, 4, 8, 10, 12, which need launcher runs, #62 answers and blockers). Paths: `internal/stats/suggest.go`.
16. **Data out.** `report.json` gains the stats; `GET /api/v1/stats?repo=&days=` with read access. Paths: `internal/web/stats.go`, `docs/stats.md`.
17. **Your repositories: stats sections** (what to change, where the time went). Projects grouping after PR #71's steps; until then everything is under "Not in a project". Paths: `internal/web/templates/org.html`, `internal/web/org.go`.
18. **Report: stats sections** (what to change, where the time went, wasted work, agents). Paths: `internal/web/templates/report.html`, `internal/web/report.go`.

Tests use fixed events and a fixed clock; no real code host.

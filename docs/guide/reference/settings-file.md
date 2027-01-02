# Settings file (.mergepace.yml)

**Most people never need this file**: the **Work**, **Agents**, **Knowledge** and **Merging** pages set
most of the same things. If you do, start from
[the small-team example](#example-a-small-team) and change only what you
need. The rest of this page is for looking things up.

A repository's settings live in one file at its root: `.mergepace.yml`.
Every setting has a default, so the file can be empty or missing. Write
only the settings you want to change.

Mergepace refuses a key it doesn't know, and it tells you the line. This
catches typos: a misspelled rule would otherwise match more than you meant.

This page lists every key. For the reasons behind the merge rules, see
[How to set merge rules for a solo owner](../how-to/set-merge-rules-solo.md)
and the [merge rules design](../../merge-rules.md).

## How to read this page

- **Key**: the name, with dots for nesting. `pace.min_agents` means the
  `min_agents` line under `pace:`.
- **Type**: what the value looks like. A *list* is written with dashes
  under the key, or in square brackets: `[docs/**, README*]`.
- **Default**: what Mergepace uses when the key is left out.

```yaml
pace:
  max_agents: 4
tasks:
  label: ready-for-agent
```

## Where agents work

### agents

Tells Mergepace which pull requests came from agents, so that the merge
rules can treat them differently from people's.

| Key | Type | Default | What it does |
|---|---|---|---|
| `agents.branch_prefixes` | list | `claude/`, `codex/`, `copilot/`, `cursor/`, `agent/` | A pull request whose branch starts with one of these is an agent's. |
| `agents.authors` | list | none | GitHub accounts whose pull requests count as agents'. Use it for a bot that opens pull requests from other branch names. |
| `agents.branch_name` | text | `{type}/{issue}-{slug}` | How the branch Mergepace suggests for a task is named. `{type}` is the kind of change (`feat`, `fix`, …), `{issue}` the issue number, `{slug}` the title in lower case letters, digits and dashes, and `{task}` the task's number. It needs `{issue}` or `{task}`, so each task gets its own branch, and every name it makes must be one git accepts (no `..`, `~`, `^`, `:`, spaces, no leading `-` or `/`, no `.lock` at the end). A pattern that can't be used is refused when you save it, with the reason; one that still gets read is replaced by the default, so a task always has a branch. |
| `agents.labels` | list | none | Labels that start another agent on GitHub (one you start by labelling an issue). An issue carrying one counts as taken: Mergepace doesn't hand it out. An issue assigned to anyone always counts as taken, whatever this list says. Up to 20 labels of 1 to 50 characters, without commas, and not the task label. |
| `agents.branch_types` | map | none | Sets the type for a label or a title start, over Mergepace's own rules. Each entry is `agents.branch_types.<source>`, where `<source>` is the label or title start and the value is the type. A key that ends in a colon (`"Polish:"`) is a title start; any other key is a label. A type is 1 to 20 characters from `a-z`, `0-9` and `-`. A title start is tried first, then labels in alphabetical order. |

```yaml
agents:
  branch_prefixes: [claude/, agent/]
  authors: [my-release-bot]
  branch_name: "users/bot/{type}-{issue}"
  branch_types:
    enhancement: feat
    "Polish:": style
    security: fix
  labels: [my-agent]
```

The branch name is only a suggestion. Which pull requests count as agents' is
still decided by `branch_prefixes` and `authors`, which this setting doesn't
change. To keep them in step, start your pattern with one of your prefixes, for
example `agent/{type}-{issue}`. Naming applies to tasks that are issues; any other task
keeps its own name.

### hot_files

| Key | Type | Default | What it does |
|---|---|---|---|
| `hot_files` | list | none | Shared files that many tasks touch, such as a changelog or a routes file. The report marks them. To hand out the tasks that change them one at a time, list them under `routing.one_at_a_time`. |

```yaml
hot_files: [src/routes.ts, package-lock.json]
```

### skills_only

| Key | Type | Default | What it does |
|---|---|---|---|
| `skills_only` | on or off | `false` | Start the agent with only the skills Mergepace puts in place, where the agent tool can do that (Claude Code can). For an agent tool that can't, the start line says "This agent tool can't limit skills" and the run goes on. It only applies to runs Mergepace starts itself (`mergepace work` and the CI launcher); for routines and webhooks, skills are told, not put in place. Turning it off is looser, so Mergepace lists a "Looser:" line first. A repository changes its own with **Only these skills** on its **Knowledge** page (**Documents and skills**, under **Changed less often**); it can turn it on, never off what the server's file or a level above turned on, and with a `stricter` lock it can only turn it on. |

```yaml
skills_only: true
```

### prompts

| Key | Type | Default | What it does |
|---|---|---|---|
| `prompts.about_code` | `on` or `off` | `on` | Tell builders and reviewers a few facts about the repository's code, right after their role's own text: its main languages, the folders that hold most files, where tests go, and the folders where reviews asked for changes most often in the last 14 days. Mergepace works them out in fixed sentences from the file list of the main branch it already keeps and the review findings it saved: it reads nothing from the code host for it, asks no model, and never uses file contents, titles or comments. A folder is named only when its name is plain letters, digits, `.`, `_`, `-` and `/`. The text is at most 1,500 characters, and a line with nothing true to say is left out. While no file list is kept yet the start gets no text, never a wait. Other roles never get it. `off` leaves it out. In the server's file, this is what every repository starts from; a workspace or a repository sets its own with the [settings API](agent-tools-and-api.md) (`/api/v1/levels/settings/prompts.about_code`). Off is stricter: under a `stricter` lock lower levels can only turn it off, and turning it on again is looser, so Mergepace lists a "Looser:" line first. Any other value is refused, and a saved value Mergepace can't read counts as `off`. See [the texts Mergepace gives agents](../../prompts.md#what-builders-and-reviewers-are-told-about-the-code). |

```yaml
prompts:
  about_code: off
```

### routing

| Key | Type | Default | What it does |
|---|---|---|---|
| `routing.one_at_a_time` | list | none | Up to 50 files or patterns that only one open agent pull request at a time changes. While one changes a file listed here, Mergepace doesn't hand out tasks whose `Paths:` line names it. A pattern counts as one file. Tasks without a `Paths:` line aren't held. In the server's file, this is the list every repository starts from; a repository changes its own on its **Work** page (**Order**, under **Changed less often**, **One change at a time**), and a workspace with the settings API ([how tasks wait](../../tasks.md#files-only-one-pull-request-at-a-time-changes)). |
| `routing.folders_first` | on or off | `true` | Hand out tasks in folders with no open agent pull request first, so work goes where nothing queues for merging. Off keeps tasks in their plain order. Turning it off is looser, so Mergepace lists a "Looser:" line first. In the server's file, this is what every repository starts from; a repository changes its own on its **Work** page (**Order**, under **Changed less often**, **Quiet folders first**), and a workspace with the settings API ([how tasks wait](../../tasks.md#folders-with-nothing-open-first)). |

Tasks handed out first aren't a file setting: up to 10 tasks go out before the rest, each for 7 days or until it is done, set in **Work › Order** (**Tasks moved to the top**) only, by admins ([tasks handed out first](../../tasks.md#tasks-handed-out-first)).

```yaml
routing:
  one_at_a_time: [api/openapi.yaml, "src/routes/*.ts"]
  folders_first: true
```

### suggestions

| Key | Type | Default | What it does |
|---|---|---|---|
| `suggestions.apply` | text | `auto` | What Mergepace does with its own suggestions, strictest first. `ask`: each one waits for a person. `auto`: Mergepace makes the small, safe ones itself, with a notice and Undo. `try`: it also tries a change for 14 days and keeps it only if it helped. See [How trying works](#how-trying-works). |
| `suggestions.ranges` | the fewest and the most for each number | none | How far each number below may move while Mergepace tries it under `try`, each as `{fewest: N, most: M}`, from 1 up. A number with no range, or one Mergepace can't read or that is upside down (the fewest above the most), isn't tried. A narrower range is stricter: under a `lock:` of stricter, lower levels can only narrow each range, and with no range above, nothing is tried below. A wider range is looser, and its confirmation names the number and both ranges. A key it doesn't know is refused. |
| `suggestions.ranges.review_parallel.fewest`, `suggestions.ranges.review_parallel.most` | whole numbers | none | The range for reviewers at once, up to 50. |
| `suggestions.ranges.agents.fewest`, `suggestions.ranges.agents.most` | whole numbers | none | The range for the most agents at once, up to 100. |
| `suggestions.ranges.max_open_per_folder.fewest`, `suggestions.ranges.max_open_per_folder.most` | whole numbers | none | The range for the most open pull requests per folder, up to 100. |
| `suggestions.try_orgs` | list | empty | Only in the server's file: the workspaces that are offered `try`, any case. Empty offers it to none. |

```yaml
suggestions:
  apply: ask
  ranges:
    review_parallel: {fewest: 2, most: 4}
    max_open_per_folder: {fewest: 1, most: 4}
  try_orgs: [fabrikam]
```

#### What it may change by itself

With `auto` and `try`, Mergepace makes only changes that are never less strict
and cost nothing. There are three:

- adding a file many pull requests changed at once to `routing.one_at_a_time`;
- handing out first, for 7 days, a task 3 or more tasks waited on;
- turning on `routing.folders_first`.

In the app it is **May it make safe changes itself?** (**Agents › AI
helper**), with three choices: *Ask me first*, *Yes, with Undo* and *Yes, and
try others*. The third shows only for workspaces listed in
`suggestions.try_orgs`; a saved `try` in a workspace that isn't listed counts
as `auto`.

In the server's file, `suggestions.apply` is what every repository starts from;
admins of a workspace or repository can set their own with the settings API.
`lock:` can lock it, or allow only stricter: then lower levels can only move
towards `ask`. Any other value is refused, and a saved value Mergepace can't
read counts as `ask`. An update never moves anyone to `try`.

#### How trying works

With `try`, Mergepace tries a change before it keeps it, one at a time in a
repository. It starts with the problem that has the most waiting in the Report:

- pull requests wait for the reviewer agent, and more reviewers would help: one
  more reviewer at once, inside `suggestions.ranges.review_parallel` and never
  more than double;
- tasks wait for an agent: one more agent at once, inside
  `suggestions.ranges.agents` and never more than double;
- pull requests wait behind another one in the same folder, and "Folders with
  nothing open first" is on: one fewer open pull request per folder, inside
  `suggestions.ranges.max_open_per_folder`. Where that setting is off, turning it
  on, or adding a file many pull requests changed at once to
  `routing.one_at_a_time`.

A blocking task is handed out first as with `auto`; its line says "Not
measured", because it can't be switched by day.

**While it tries.** The change is on for 7 of the next 14 UTC days, picked at
random, one day of each pair. Your saved value stays on the other days, and the
saved setting doesn't change. `next_task` and the agents Mergepace starts use the
same value on any day, and the fewest agents at once never ends up above the
most being tried. The daily start budget and the workspace's cap still win over
it.

**When it keeps a change.** It watches merges for 7 more days. It keeps the
change only if all of this is true:

- the goal is at least 20% better on its days (reviews waited less for
  reviewers; for the others, tasks took less time from their start to merged);
- it isn't likely to be luck;
- main didn't break, merges weren't undone, and changes asked and tokens didn't
  go up more on its days.

A kept number is saved as a change by Mergepace, in the setting's history. A kept
change of the other two is made as its suggestion makes it, with the notice and
Undo. 30 days later Mergepace compares a kept number with the one before it, for
14 more days. When the kept one no longer passes, the one before it is put back,
with a line in the setting's history. When an admin changed the setting since, it
is left alone.

**When it stops.** A trial ends at once when two merges on its days break main,
an admin changes that setting, a level above locks it, everything is paused, or
`try` is no longer picked. A change that ended without being kept isn't tried
again for 90 days.

**Turning it on.** Moving to `try` is less strict. One "Looser:" question lists
each number Mergepace may try, with its range filled in (half to double the value
in force; 1 to 4 for open pull requests per folder; a range already in force is
kept). Nothing is saved until you confirm.

**A line for builders.** When no number can be tried, `try` may also try one line
for builders, when 3 or more pull requests in 14 days had blocking review
findings on files in the same folder: "Reviews often ask for changes in
`<folder>`: run its tests before you push." It is tried on half the builder starts
and kept only if fewer of their tasks get changes asked; see [the texts Mergepace
gives agents](../../prompts.md).

A trial never touches merge rules, approvals, required checks, permissions,
budgets or the reviewers' text. See [suggestions Mergepace makes for
you](../../stats.md#suggestions-mergepace-makes-for-you).

### live_page

| Key | Type | Default | What it does |
|---|---|---|---|
| `live_page.repositories` | list | empty | Only in the server's file: the public repositories, as `owner/name`, with a page anyone can open at `/live/<owner>/<name>` without signing in. Empty, no repository has one. Its JSON also carries the last 7 days' numbers as `week`. See [a live page anyone can open](../../hosting.md#a-live-page-anyone-can-open). |

```yaml
live_page:
  repositories: [acme/app]
```

### weak_spots

Only in the server's file: whether this server looks for its own weak spots, places where Mergepace itself gets in the way. With all three at their default, nothing is counted. See [weak spots](../../server-problems.md#weak-spots).

| Key | Type | Default | What it does |
|---|---|---|---|
| `weak_spots.own` | list | empty | Your own workspaces, by name or address, or your accounts on the code host. Their work is counted, and a problem seen there 3 times in a week is enough for a task. Up to 100. |
| `weak_spots.everyone` | true or false | `false` | Count every workspace that didn't turn it off on its **Workspace** page. Say so on your privacy page first: see [counting every workspace](../../hosting.md#counting-every-workspaces-weak-spots). |
| `weak_spots.tasks` | true or false | `false` | Open a task for each problem in `MERGEPACE_PROBLEMS_REPO`. Off, Operator › Weak spots only lists them. |

```yaml
weak_spots:
  own: [acme]
  everyone: false
  tasks: false
```

### generated

| Key | Type | Default | What it does |
|---|---|---|---|
| `generated` | list | `**/*.gen.*`, `**/*_gen.go`, `**/*.pb.go`, `**/generated/**`, `**/dist/**`, `**/*.min.js`, `**/*_pb2.py`, `**/*_pb2_grpc.py`, `**/__generated__/**`, `**/*.generated.*` | Files that tools produce. Committing them by hand causes conflicts, so agents are told to leave them alone. |

## How many agents run

### pace

| Key | Type | Default | What it does |
|---|---|---|---|
| `pace.target_merge_hours` | number | `2` | How long Mergepace aims for a pull request to take from task to merge. Time while everything was paused isn't counted. More than 0. |
| `pace.min_agents` | whole number | `1` | Agents to keep running for the repository when there is work. At least 1. |
| `pace.max_agents` | whole number | `8` | Most agents running at once for the repository. At least `pace.min_agents`. |
| `pace.daily_starts` | whole number | `24` | Most agents Mergepace may start for the repository in 24 hours. From 1 to 100,000. |
| `pace.max_open_per_folder` | whole number | `2` | Most open agent pull requests plus claims one folder may have before `next_task` hands out no more tasks that change it. Mergepace merges one pull request per folder per CI run, so more only queue. Tasks in folders with nothing open go first. From 1 to 100; lower is stricter, and a value Mergepace can't read counts as `1`. In the app it is **Open changes per folder**, on **Agents** under **How much**. |

```yaml
pace:
  min_agents: 2
  max_agents: 4
  daily_starts: 50
```

**Agents**, and Setup (the repository's Setup page), have one choice, the size (on **Agents**, in
**Agents at once**), that
sets `pace.max_agents`, `pace.daily_starts` and `review.parallel` together:
Low is 2, 10 and 1; Normal is 8, 24 and 2; High is 20, 200 and 3. A new
repository starts on Low, and with `merge.approval_carries_over` on (unless a
workspace, project or the server locks it off or allows only stricter). It
saves the values on the repository, not in `.mergepace.yml`. A repository
already connected, or one with no saved settings, keeps `approval_carries_over`
off.

### Limits per repository

Two limits are not keys in `.mergepace.yml`: they are settings saved on the server, a workspace or repository, like "Reviewers at once". A level below can only lower them, never raise them above the level above. Leave them alone unless one repository is sending far more than the rest. Change them in **Agents › Agents at once**, under **Changed less often**
(**Most open tasks**, **Most agents waiting**); raising one asks **Looser:** first.

| Setting | Type | Default | What it does |
|---|---|---|---|
| Most open tasks | whole number | `1000` | Most open tasks in Mergepace's own task list for the repository. At the number, the next task is refused with "already has N open tasks": finish or remove some, then send it again. From 1 to 10,000. |
| Most waiting workers | whole number | `100` | Most worker slots that may wait for work from the repository at once. Over it, a worker's wait is answered with `429` and `Retry-After: 60`, and it asks again a minute later. From 1 to 10,000. |

A number outside the limits, or one Mergepace can't read, is refused when you save it. One saved before these settings existed, or not set, uses the default. If Mergepace can't read a repository's settings yet, it keeps the defaults until it can.

### ci

| Key | Type | Default | What it does |
|---|---|---|---|
| `ci.settle_seconds` | whole number | `120` | Seconds the CI step waits before it checks whether a newer push has replaced this one. Zero or more. |
| `ci.batch_main` | yes or no | `true` | Not used yet: Mergepace reads it, but nothing acts on it yet. |
| `ci.runners` | whole number | `0` | How many CI runners take jobs at once. `0` means unknown: the CI queue is then left out of the agent count. Zero or more. |
| `ci.rerun_failed_on_main` | yes or no | on where agents may take tasks and GitHub lets Mergepace write to CI | When a run on your default branch's newest commit fails, Mergepace runs its failed jobs once more before it calls main broken. If they pass, main stays green and no fixer starts. If they fail again, GitHub refuses, or they haven't finished after 30 minutes, main is broken as usual and a fixer starts. While they run, main counts as broken: merges wait, and agents keep working without the number of agents growing. Each run is re-run at most once. It writes to the repository's CI, so it needs the GitHub App's **Actions: read and write**. Where nobody set it, it is on in **Hand out work** and **Full** once the App already has that permission; without it, it stays off and nothing asks for it. Before the first re-run, **Needs you** tells the repository ("Run failed or stopped tests once more", with **Turn off**), and nothing is run again for 24 hours, or until **Keep them on**. Set it in **Merging › Tests fail at random** (**Run them again on main?**), or for every repository in a workspace (its **Defaults** page, **When something goes wrong**), in the repository's own file on its default branch, or in the server's file for every repository. The repository's own file turns it on whatever the repository's own page says, and the **Merging** page then shows it on and names the file. Otherwise the nearest level that sets it counts: repository, workspace, then the server's file. A workspace can lock it off (or allow only turning it off) for the repositories below: the lock holds against the repository's own file too, and the **Merging** page then says so. Turning it on lists a "Looser:" line first. If GitHub refuses the re-run, the **Merging** page says the setting waits for the permission and points to Setup, which has the link to grant it; nothing is run again until then. `false` in any of these places keeps it off, and so does a lock above. Any value but `true` counts as `false`. See [Flaky tests on main](../../ci.md#flaky-tests-on-main). |
| `ci.rerun_stopped_on_pulls` | yes or no | on where agents may take tasks and GitHub lets Mergepace write to CI | When the newest commit of an open pull request has a CI run that was cancelled or never started, that lost its runner, or whose jobs all failed before any test ran (for example a service container that wouldn't start), Mergepace runs it again once. A run where a test failed is never run again. A run that is already on its second attempt is never run again. If it stops again, or GitHub refuses, Stuck now says so and **Run again** stays a button. It writes to the repository's CI, so it needs the GitHub App's **Actions: read and write**. Where nobody set it, it is on in **Hand out work** and **Full** once the App already has that permission; without it, it stays off and nothing asks for it. Before the first re-run, **Needs you** tells the repository ("Run failed or stopped tests once more", with **Turn off**), and nothing is run again for 24 hours, or until **Keep them on**. Set it in **Merging › Tests fail at random** (**On pull requests, when they stopped by themselves?**), in the repository's own file on its default branch, or in the server's file for every repository; a file that turns it on wins, and the panel says so. `false` in any of these places keeps it off. Any value but `true` counts as `false`. See [Stopped runs on pull requests](../../ci.md#stopped-runs-on-pull-requests). |
| `ci.setup_steps` | list of step names | none | Steps of your own that only set up a job before any test runs, such as a composite action that checks the runner's free disk (`Run ./.github/actions/check-disk`). Write each name exactly as the job's log shows it. When a job fails in one of these steps, or in GitHub's own **Set up job** or **Initialize containers**, and no later step ran, the tests never ran: Mergepace starts no agent to fix it and says so on Stuck now, and with `ci.rerun_stopped_on_pulls` on it runs it again once. A summary job that fails only because those jobs did counts the same. A job that failed beside them on its own, or a step that ran after them, still counts as failing tests. Only plain text names count, at most 20, each at most 200 characters. Set it in the repository's own file on its default branch, or in the server's file for every repository: both lists count. See [Stopped runs on pull requests](../../ci.md#stopped-runs-on-pull-requests). |
| `ci.rerun_reported_flaky_on_pulls` | yes or no | on where agents may take tasks and GitHub lets Mergepace write to CI | When a builder reports that the only failure on its pull request is a flaky test outside its change, Mergepace runs the failed jobs of the pull request's newest commit once more, and starts no other builder for that commit until they finish. If they pass, the test is noted as flaky. If they fail again, or no result comes within an hour, a builder starts as usual and is told the jobs already ran again. Each commit is run again at most once. It writes to the repository's CI, so it needs the GitHub App's **Actions: read and write**. Where nobody set it, it is on in **Hand out work** and **Full** once the App already has that permission; without it, it stays off and nothing asks for it. Before the first re-run, **Needs you** tells the repository ("Run failed or stopped tests once more", with **Turn off**), and nothing is run again for 24 hours, or until **Keep them on**. Set it in **Merging › Tests fail at random** (**On pull requests, when an agent says they fail at random?**), in the repository's own file on its default branch, or in the server's file for every repository; a file that turns it on wins, and the panel says so. `false` in any of these places keeps it off. Any value but `true` counts as `false`. See [Flaky tests a builder reports](../../ci.md#flaky-tests-a-builder-reports). |
| `ci.not_mine_other_prs` | whole number | `3` | How many other open pull requests must fail the same tests (in the last 24 hours) before a pull request's failure counts as shared: Mergepace then waits for the shared fix and starts no agent to fix that pull request. A lower number blames the shared cause on less evidence. From 2 to 20; any other value, or one Mergepace can't read, counts as `3`. Set it in the repository's own file on its default branch, or in the server's file for every repository; the repository's value wins. See [A failure shared with other pull requests](../../ci.md#a-failure-shared-with-other-pull-requests). |
| `ci.trusted_statuses` | list of `name` and `by` pairs | none | Commit statuses that count as passed even when the account that posts them also made commits in the pull request. Normally Mergepace ignores a green status from anyone who wrote or committed in the pull request, the agents' accounts too, so an agent can't mark its own work as passed. If your CI posts its status with the same account your agents use (for example a self-hosted CI that posts with your token), list that status here. `ci.trusted_statuses.name` is the status name your CI posts, such as `ci`, exactly as written. `ci.trusted_statuses.by` is the account that posts it. `ci.trusted_statuses.by_id` is optional: that account's numeric ID, so a renamed account's login taken by someone else doesn't count. Only the listed name and account count: every other status from a commit author is still ignored, and a failing or pending status still counts as usual. This loosens a rule, since an agent using that account could post the status itself, so it is off unless set. At most 20 pairs. A list Mergepace can't read trusts no status. In the server's file, this is what every repository starts from; admins of a workspace can set their own list with the settings API, and a level below can only keep fewer of its pairs when it is set to only stricter. `lock:` can keep repositories to the server's pairs. |

## Where agents get their work

### tasks

Tasks are open issues that someone marks for agents.

| Key | Type | Default | What it does |
|---|---|---|---|
| `tasks.label` | text | `agent-ready` | The label that marks an issue as ready for an agent. It can't be empty or hold invisible characters. |
| `tasks.urgent_label` | text | `agent-urgent` | An issue with this label and the task label is handed out first. Leave it empty to turn this off. No invisible characters. |
| `tasks.strong_label` | text | `agent-strong` | Marks big or risky work, for a strong agent. No invisible characters. |
| `tasks.light_label` | text | `agent-light` | Marks small, low-risk work, for a light agent. No invisible characters. |
| `tasks.question_label` | text | `needs-answer` | Marks an issue whose agent asked a question nobody has answered. Such an issue is not handed out. On a pull request, it stops Mergepace starting builders or another reviewer for that pull request until someone removes it. While an issue carries it, Mergepace doesn't merge, and `can_merge` doesn't allow, a pull request that closes that issue ("Closes #7"; not one that is only "Part of #7"). 1 to 50 characters, no commas, no invisible characters, and different from the other task labels. |
| `tasks.plan_label` | text | `plan` | Add it to an issue and the planner turns the issue into tasks for builders (with `planner` set to `questions_and_plans` or `all`). Same rules as the question label, and different from it. |
| `tasks.focus` | list | none | Up to 10 labels, in order. Tasks with the first label go first, then the second, and so on. Each is 1 to 50 characters, with no commas and no invisible characters. |
| `tasks.create_label` | yes or no | `false` | Lets Mergepace create the task label when the repository doesn't have it. It writes to the repository, so it is off by default. |
| `tasks.planner_tasks` | text | `planner` | Who writes the planner's tasks. `planner`: the planner opens its own task issues. `github`: Mergepace writes them as GitHub issues, while GitHub issues is a place tasks come from. Picking it in **Agents › Planner** (under **Changed less often**, **Who writes the planner's tasks**) asks "Looser:" first. A value Mergepace can't read counts as `planner`. A repository's own file can't set it: only the server's file and the app do. The server's file can lock it with `lock:` (see `lock.<setting>.mode` below; `locked`, or `stricter`: lower levels may only move towards `planner`). See [Who writes the planner's tasks](../../tasks.md#who-writes-the-planners-tasks). |

"Invisible characters" in a label are characters that draw nothing or hide what you see, such as zero-width spaces, line separators or direction marks. Emoji made of joined emoji, such as 👩‍💻, are fine in every label.

```yaml
tasks:
  label: ready-for-agent
  focus: [bug, security]
```

### planner

The planner is an agent Mergepace starts to help your builders. With
`planner` on and a launcher that serves the planner role, Mergepace starts a
planner to answer builders' questions and, from `questions_and_plans`, to turn
issues with the plan label into tasks. It starts at most one at a time and at
most `planner_daily` a day that wrote no task (a run during which a new task
appeared isn't counted). With `all`, the planner also turns what reviewers
left over into issues. With `planner_follow_up_tasks` on, those issues get the
task label, so builders take them without a person.

| Key | Type | Default | What it does |
|---|---|---|---|
| `planner` | text | `off` | What the planner may do: `off`, `questions` (answer builders' questions), `questions_and_plans` (also turn issues with the plan label into tasks) or `all` (also turn what reviewers left over into issues). Any value Mergepace can't read counts as `off`. |
| `planner_daily` | whole number | `20` | Most planner runs for the repository in a day that wrote no task: a run during which a new task first appeared in the ready list isn't counted. Every start still counts inside `pace.daily_starts`. From 1 to 50. A value outside counts as `20`. |
| `planner_skip_limit` | whole number | `5` | How many times in 24 hours a task may be skipped for files or `After:` before the planner takes the task label off it and comments which pull request holds the files (it puts the label back once that pull request has merged). `0` turns this off. From 0 to 50. A value outside counts as `5`. It is also a level setting ("Planner skip limit"): a level below can only lower it, and can't turn it off while a level above has it on. The default works with no change. |
| `planner_follow_up_tasks` | yes or no | `false` | Gives the planner's follow-up issues the task label, so builders take them without a person. Off, a person adds the label. |
| `ideas` | text | `ask` | Who accepts `idea` issues: `ask` (they wait for a person) or `decide` (with `planner: all`, agents may accept ideas that make the team faster, cheaper or more reliable, and turn them into tasks). With `decide`, Mergepace holds a task whose `Paths:` line is missing or could reach agent rules, `.mergepace.yml` or CI until a person allows it on Today, and one whose `Paths:` line can't be read until the line is corrected. An agent's own claim is held the same way: a claim naming files that could reach those is refused unless they sit inside the `Paths:` line of the task it claims, and that task is allowed (or never needed it) (see "Tasks held for a person" in [the planner agent](../../tasks.md#the-planner-agent)). Any value Mergepace can't read counts as `ask`. |
| `design.paths` | list | the `design` folder inside `docs` | Where your designs are. When the planner turns an idea into tasks and the idea changes a design document under these paths, one task is that design change. List up to 10 paths, each up to 200 characters, relative to the repository's root (like `specs/**`); entries that aren't valid paths are left out, and a list that is empty or unreadable counts as that default. It never changes a rule: the planner still never writes files, and which tasks wait for a person doesn't read it. |

```yaml
planner: all
planner_daily: 10
planner_skip_limit: 5
planner_follow_up_tasks: true
ideas: ask
```

`design.paths` is written under `design:`:

```yaml
design:
  paths: [specs/**]
```

In **Agents › Planner** (a rare one is under **Changed less often**), only
admins change them. Raising `planner`, turning on
`planner_follow_up_tasks`, setting `ideas` to `decide` ("Looser: agents decide
which improvements get built"), or renaming the plan label while the planner
makes plans lists what agents may then do ("Looser:") before anything is
saved; lowering or turning off doesn't ask. A saved plan label Mergepace can't
read counts as `plan`, a saved follow-up value it can't read counts as off,
and a saved `ideas` value it can't read counts as `ask`.

### improver

The improver is an agent Mergepace can start to look at how your agents work
together and open bug and idea issues about it. It never changes code.
Mergepace starts one, through a launcher that serves the improver role, once
its time has passed since the last one, and only if a pull request merged or
something got stuck since then: one at a time, and none while main is broken.

| Key | Type | Default | What it does |
|---|---|---|---|
| `improver` | text | `off` | How often the improver may start: `off`, `daily` (at most once a day) or `every_6h` (at most every 6 hours), each only when a pull request merged or something got stuck since its last start. Any value Mergepace can't read counts as `off`. |
| `improver_daily` | whole number | `4` | Most improver starts for the repository in a day, counted inside `pace.daily_starts`. From 1 to 50. A value outside counts as `4`. |

```yaml
improver: daily
improver_daily: 2
```

In **Agents › Improver** (**Improver runs a day** under **Changed less often**),
only admins change them. Turning `improver` on shows
"Looser: An agent may open bug and idea issues about how the team works"
before anything is saved; changing how often, or turning it off, doesn't ask.

### qa and security

Two more agents Mergepace can start. Both are off by default.

- The **QA tester** uses your app like a person, in its own browser, and
  opens bug issues with the steps it took, what it expected and what it saw.
  Mergepace never opens the app's address itself and never keeps a login for
  your app: a test account, if it needs one, is the agent's own setting.
- The **security reviewer** (**Security check after merging** on Agents) looks for security problems and sends what it
  finds to Mergepace only, never to GitHub, so a finding is never public.
  See [Security findings](../../security-reviewer.md).

You can also turn the QA tester on and give its address in **Agents › QA
tester**, without editing this file. Settings saved there are the repository's own and win over this file.

| Key | Type | Default | What it does |
|---|---|---|---|
| `qa` | text | `off` | When the QA tester may start: `off`, `after_deploy` (after a successful deploy of the default branch) or `daily` (once a day). Any value Mergepace can't read counts as `off`. |
| `qa_url` | text | empty | The address of the app the QA tester opens. It must start with `https://` and can't hold a user name or password; an address on your own network is fine, since only the agent opens it. Leave it out to use the address of your deploys, when Mergepace knows one. |
| `security` | text | `off` | When the security reviewer may start: `off`, `weekly` (once a week, if anything merged) or `risky_merges` (after a merge that changed the merge rules' risky files; a burst of merges makes one start). Any value Mergepace can't read counts as `off`. |

```yaml
qa: after_deploy
qa_url: https://staging.example.com/
security: risky_merges
```

The server's file sets them for every repository; a workspace
or repository changes them through the levels API
(`/api/v1/levels/settings/qa`, `qa_url` and `security`), where a level above
can lock them, or, for `qa` and `security`, allow only values closer to
`off`. A server file with any other value, or a `qa_url` that doesn't start
with `https://`, stops the server at start and says what to change; the API
refuses the same with what to do next.

### recovery

What Mergepace does when work gets stuck: see
[How to choose what happens when work gets stuck](../how-to/when-work-gets-stuck.md). Mergepace first
tries its own rules; after the time under **Stuck means**, it works out the cause and
tells you, or does one safe action and then tells you.

| Key | Type | Default | What it does |
|---|---|---|---|
| `recovery.mode` | text | `tell` | `off` (rules only), `tell` (a Needs-you item and a message with the cause and one button; nothing is done for you) or `fix` (one safe action, then a message). Choosing `fix` asks "Looser:" first. Any value Mergepace can't read counts as `tell`, never `fix`. |
| `recovery.helper` | text | `hosted` on a server with the hosted model, `rules` on any other | Who works out the cause: `rules` (the rules' own words), `hosted` (the hosted service's model, where it offers one), `model` (your own model key) or `agent` (your own agent: one of your agent connections). Any value Mergepace can't read counts as `rules`. With `hosted` and no hosted checks left this month, your workspace's own model key is used, then rules. |
| `recovery.connection` | text | empty | For `model` and `agent`: the ID of the connection to use (for `model`, a model key the repository's own workspace added; for `agent`, the ID of an agent connection on the Agents page). Without one, or with a model key or agent connection of another workspace or one that was removed, `rules` is used. An agent connection saved before Mergepace kept repository IDs isn't used either: set it up again on the Agents page. |
| `recovery.after_minutes` | whole number | `30` | How long work is stuck before recovery looks at it: from 10 to 1440. |
| `recovery.actions_a_day` | whole number | `10` | The most actions recovery takes a day in one repository: from 1 to 50. |
| `recovery.checks_a_month` | whole number | `300` | The most times a month recovery asks one model or agent connection: from 1 to 100000. Past it, the rules' own words are used. |

```yaml
recovery:
  mode: fix
  helper: model
  connection: c-1a2b3c
```

With `helper: agent`, Mergepace starts that connection once for each check,
in a recovery run. The run reads what is stuck and answers once. The run's
Mergepace key only reads the case and answers; it can't take tasks, review
or merge through Mergepace. That key isn't all the run has:

- A run through a person's connector session keeps that person's other
  rights; only its answer needs the recovery key, which only the account
  the connection runs as (`runs_as`) gets. A connector connection without
  `runs_as` can't answer, so the check tells a person at once.
- A run on a worker uses the computer's own git sign-in, as the worker's
  other runs do; Mergepace gives it no git access and `--open-pr` opens no
  pull request for it.
- A CI job started by a start event gets the start's role in its workflow's
  `role` input: if that input lists the roles it allows, add `recovery`.

Mergepace checks the answer against what is stuck by then and decides, as it
does for a model. Each check counts toward `recovery.checks_a_month` for the
connection; past it, the rules' own words are used and nothing is started.
The start counts toward the day's starts and the connection's hourly limit
like any other; a recovery start that fails doesn't hold back the
connection's other starts. When the connection is paused or gone, its start
is held, or no answer comes within 30 minutes, the check tells a person with
the rules' own words.

```yaml
recovery:
  helper: agent
  connection: l-1a2b3c
```

Each can be set per workspace or repository through the levels
API; `lock:` can lock any of them, and `recovery.mode`,
`recovery.actions_a_day` and `recovery.checks_a_month` can also be locked to
stricter values only (closer to `off`, or fewer).

### helper_uses

What else the helper may do besides working out stuck work: see
[What else the helper may do](../how-to/when-work-gets-stuck.md#what-else-the-helper-may-do).
Each switch is `on` or `off`. Left out, it follows `recovery.helper`: on with
`hosted`, `model` or `agent`, off with `rules`. With `rules` every use is off,
even one set to `on`. Any value Mergepace can't read counts as `off`. A
suggestion waits for a person to apply it, whatever `suggestions.apply` says,
with one exception: only under `suggestions.apply: try`, Mergepace may try a
prompt suggestion that only adds text for builders. It gives the text to half
of the builder starts and keeps it only if the numbers show it helped; see
[`suggestions.apply`](#suggestions) and
[What else the helper may do](../how-to/when-work-gets-stuck.md#what-else-the-helper-may-do).

| Key | Type | Default | What it does |
|---|---|---|---|
| `helper_uses.token_report` | text | follows the helper | Once a week, up to 3 suggested changes to a setting or a role's text, with the numbers behind them. |
| `helper_uses.task_files` | text | follows the helper | A suggested file list for a task. |
| `helper_uses.approver_summary` | text | follows the helper | Five short lines for the person who must approve a pull request. |
| `helper_uses.prompt_suggestions` | text | follows the helper | Once a week, a suggested change to one role's text or one rule for agents. |
| `helper_uses.errors` | text | follows the helper | Notes on a task made from an error in your app: a title, the likely cause and files to look at. Shown on the task, never applied. |

```yaml
helper_uses:
  task_files: off
```

### app_errors

What happens with errors from your app. All three follow the levels, and a
stricter level wins. Any value Mergepace can't read counts as the strictest
(`off`, `names`, `list`).

| Key | Type | Default | What it does |
|---|---|---|---|
| `app_errors.act` | text | `off` | `off`: nothing happens. `ask`: errors become tasks, and you start them. `fix`: errors become tasks and agents may fix them. |
| `app_errors.helper_sees` | text | `names` | `names`: the helper sees names from the code only (type of error, file, function, version, how often). `text`: also the error's text, cleaned and cut to 500 characters. Only a workspace admin can set `text`. |
| `app_errors.tasks_in` | text | `list` | `list`: tasks go in Mergepace's own list. `issues`: they become issues on the code host. |

Going to `ask` or `fix`, `text` or `issues` shows what gets looser before
it is saved.

```yaml
app_errors:
  act: ask
```

The choice is offered only to the workspaces the server's file lists in
`app_errors.orgs`. Nobody is offered it by default. Anywhere else these
settings count as `off`, whatever they say. Only the server's own file counts.

```yaml
app_errors:
  orgs: [mergepace]
```

### save_work

Whether agents' unfinished edits are saved as they work, so a run that stops
(its credits ran out, it reached a time limit, it crashed) loses at most about
5 minutes. See [Saved work](../../saved-work.md) for what is saved, where, and
the small script that does it.

| Key | Type | Default | What it does |
|---|---|---|---|
| `save_work` | `on` or `off` | `off` | With `on`, the answer that hands out a task also names a saved branch for the claim (under `mergepace/saved/`) and the files it may save; the script pushes the run's edits there. Mergepace deletes that branch when the task's pull request merges, when its issue closes, or 7 days after its last push. It writes to your repository, and on a public repository a saved branch is public like any other. In the server's file, this is what every repository starts from; a workspace or a repository sets its own with the [settings API](agent-tools-and-api.md) (`/api/v1/levels/settings/save_work`) or on **Agents › Connections**, under **Changed less often**. Off is stricter: under a `stricter` lock lower levels can only turn it off, and turning it on asks "Looser:" first. Any other value is refused, and a saved value Mergepace can't read counts as `off`. It needs a database, and works on GitHub only for now: anywhere else no branch is named and nothing is saved. A repository's own file can't set it: only the server's file and the app do. |

```yaml
save_work: on
```

### leftover_branches

Whether Mergepace deletes agents' branches that were left over once their
task ended: a branch that never got a pull request, one pushed to again after
its pull request merged, or the `<branch>-2` a builder pushed when the name
was taken. Your code host deletes a branch when its pull request merges, and
Mergepace already deletes its own `mergepace/` branches; nothing else deleted
these.

| Key | Type | Default | What it does |
|---|---|---|---|
| `leftover_branches` | `off`, `on`, `30 days`, `14 days` or `7 days` | `off` | How long after its last push an agent's leftover branch is deleted; `on` is `7 days`. A branch is deleted only when all of this holds: its name is one your agents' branch names make (`agents.branch_name`, with `-2`, `-3`, … after it), its task's issue is closed, no open pull request comes from it or goes into it, no claim is live on its task, and its last push is older than the wait. If Mergepace can't read one of these, the branch stays. The default branch, protected branches, a person's branches (names your agents don't make), branches of forks and a branch whose issue is open are never deleted. Its head is read again right before the delete, so a push in between keeps it. Each delete is in the history (`branch_deleted`) with the branch's name and last commit, so it can be made again, and marked when that commit never merged. Mergepace looks at a repository's branches on its own pace (about every 6 hours while it is on, once a day while it is off, never while a repository is quiet), and deletes at most 20 in one look. Turning it on asks "Looser:" first and lists what it would delete now, from its last look, marking branches with commits that never merged. In the server's file, this is what every repository starts from; a workspace or a repository sets its own with the [settings API](agent-tools-and-api.md) (`/api/v1/levels/settings/leftover_branches`) or on **Agents › Connections**, under **Changed less often**. Off is stricter, then a longer wait: under a `stricter` lock lower levels can only turn it off or wait longer. Any other value is refused, and a saved value Mergepace can't read counts as `off`. It needs a database and a code host that can list and delete branches (GitHub today); on any other, it does nothing and says so. A repository's own file can't set it: only the server's file and the app do. |

```yaml
leftover_branches: on
```

### triage and triage_daily

One more agent Mergepace can start: the **triage agent**. When someone
without write access opens an issue, Mergepace starts it to read the issue
and send Mergepace a short summary, a guess at what kind of issue it is and
the files it may touch. It writes nothing on GitHub. It is off by default,
and starts only through an agent whose only role is `triage`. See
[Triage agent](../../triage.md).

Turning it on means **people without write access can start your agent; it
reads their text with that agent's access.** Every issue an outsider opens
uses up one of its starts, and those starts count inside your agent starts a
day (`pace.daily_starts`).

| Key | Type | Default | What it does |
|---|---|---|---|
| `triage` | text | `off` | Whether the triage agent may start: `off` or `on`. Any value Mergepace can't read counts as `off`. |
| `triage_daily` | number | `4` | The most triage starts a day for each repository, from 1 to 50, counted from the starts of the last day. A number outside that counts as 4. |

```yaml
triage: on
triage_daily: 10
```

The server's file sets them for every repository. A workspace
or repository changes `triage` through the levels API
(`/api/v1/levels/settings/triage`), where a level above can lock it, or allow
only `off` below it. A server file with any other value stops the server at
start and says what to change; the API refuses the same with what to do
next.

### repo_files

Files agents and people rely on (an `AGENTS.md`, `CONTRIBUTING.md`, a pull
request template, `SECURITY.md` and so on). `repo_files` says, for each kind,
how much Mergepace cares that a repository has it. Setup shows which of these
files are missing. For a file you set to `required`, Mergepace makes one task by
itself (except in Watch only), and an agent adds the file in a pull request. It
asks an admin first for what it can't know, such as which license.

| Key | Type | Default | What it does |
|---|---|---|---|
| `repo_files.<source>` | `required`, `recommended` or `off` | `recommended` | `<source>` is a kind of file. How much a repository should have it: `agents`, `contributing`, `pr_template`, `issue_templates`, `security`, `codeowners`, `gitignore_secrets`, `readme`, `license`, `editorconfig` or `ci_tests`. A kind you leave out is `recommended`; none is `required` unless someone sets it. `gitignore_secrets` is present when the root `.gitignore` covers `.env*` and private keys; Mergepace reads that file once per check and asks for it again only when it may have changed. `ci_tests` counts only a CI run started by a push to the default branch. A file Mergepace can't read shows as "Can't check", never as missing. |

```yaml
repo_files:
  agents: required
  license: off
```

You can set it in the server's `.mergepace.yml`, and a workspace or repository can set its own for each kind. The nearest level wins
for each kind, so one repository can turn off one kind and keep the rest. A
level above can lock it (`locked`) or let levels below only tighten it
(`stricter`): the order is `off`, then `recommended`, then `required`, and
moving back along it is looser. A preview lists each such change first, for
example "Looser: CONTRIBUTING.md was required, now recommended."

A kind Mergepace doesn't know, or a value that isn't one of the three, is
refused when you save it, with the list to pick from. One that is found saved
anyway counts as `required`, never as `off`.

### leases

A claim is an agent's hold on the files for its task.

| Key | Type | Default | What it does |
|---|---|---|---|
| `leases.ttl_minutes` | whole number | `120` | How long a claim lasts before it must be renewed. At least 1. |
| `leases.quiet_minutes` | whole number | `0` | How long a claim's run may go without calling Mergepace before its claim is given back ("the run stopped calling in"), and agents are told to renew at least every half of it. `0` is the claim's full length: nothing is given back early. At least 10; a value as long as the claim or longer counts as the claim's full length. |

## What may merge

### mode

`mode:` is read only from the server's own `.mergepace.yml`, never from a
repository's file. It is the [mode](../../modes.md) of every repository that
hasn't picked its own in **Merging › Who merges**. Leave it out and repositories are in
Full, as before.

| Key | Type | Default | What it does |
|---|---|---|---|
| `mode` | `watch_only`, `hand_out_work` or `full` | `full` | What Mergepace does: `watch_only` acts on nothing, `hand_out_work` hands out work and starts agents but people merge, `full` also merges what the merge rules allow. Any other value stops the server, with a message listing the three. |

With `lock: {mode: {mode: stricter}}`, a repository can only pick this mode or
a stricter one (towards `watch_only`), and one that saved a looser mode runs in
the server's. With `locked`, every repository runs in the server's mode.

```yaml
mode: hand_out_work
lock:
  mode: {mode: stricter}
```

### merging

| Key | Type | Default | What it does |
|---|---|---|---|
| `merging.enabled` | yes or no | `true` | Lets Mergepace merge the agents' pull requests that the merge rules allow, once CI passes. Each repository can turn this off under **Merging › Who merges**. |
| `merging.standalone_folders` | list | none | Folders whose new files don't make pull requests wait for each other, such as `docs/changes` with one release note a file. A file counts for no folder in the wait for a fresh base only when it is new and sits directly in a listed folder; a changed, renamed or removed file, or one Mergepace can't tell is new, counts as before. Write each folder from the repository's top, without wildcards; at most 20. More folders is looser: two pull requests can merge on the same tests. A repository's own list (**Merging › Speed**, under **Changed less often**) wins over the server's, unless `lock.merge.mode` is `locked` or a workspace holds the merge rules. See [merge rules](../../merge-rules.md#folders-whose-new-files-stand-alone). |
| `merging.linked_folders` | list | none | Groups of folders that depend on each other, one line each, the folders joined by `+` (`backend/migrations + backend/db`); a glob works as in `Paths:` lines. For the wait for a fresh base, a change in one folder of a group counts as a change in all of them. Two to 10 folders a line; at most 20 lines. More groups is stricter; removing one is looser. A list Mergepace can't read counts as every folder belonging together. A repository's own list (**Merging › Speed**, under **Changed less often**) wins over the server's, unless `lock.merge.mode` is `locked` or a workspace holds the merge rules; under "only stricter" a repository can only add groups. See [merge rules](../../merge-rules.md#folders-that-belong-together). |
| `merging.land_label` | text | none | The label that lets Mergepace merge a pull request no agent claimed a task for, such as `land`, once the merge rules allow it. It counts only when the account that put it on last has write access or is in `agents.authors`, and never on a fork's pull request, a draft or a `mergepace/` branch. 1 to 50 characters, without commas, and not the question label. Setting it is looser. While `lock.merge.mode` is `locked` or a workspace holds the merge rules, a repository can't turn on a label of its own. See [Merge rules](../../merge-rules.md#land-a-pull-request-without-a-task). |

### merge

The merge rules say who may merge a pull request, and when. Read
[the merge rules design](../../merge-rules.md) for how they are applied.

If you leave out `merge`, the rules are the `only_docs` preset: agents
merge changes to documentation, and everything else needs a reviewer agent.

| Key | Type | Default | What it does |
|---|---|---|---|
| `merge.preset` | text | `only_docs` | A ready-made set of rules: `people_approve`, `small_changes`, `tests_pass` or `only_docs`. Leave out `rules` and `default` to use it. |
| `merge.rules` | list | from the preset | The rules, checked in order. The first rule whose conditions all hold decides. At most 30. |
| `merge.rules.name` | text | none | A name for the rule, up to 80 characters. Shown on pages. |
| `merge.rules.when.touches` | list | none | Some changed file matches one of these patterns. A folder's name (`internal/ledger`) is the folder and everything in it; where a line matches only because of that, it decides only when it is the stricter one. `"@risky"` stands for the risky-files list (the default rules write `["@risky"]`); see [`@risky`](../../merge-rules.md) in the merge rules. A pull request that moves a submodule counts as changing `.gitmodules`. A pattern Mergepace can't read (an unclosed `[`, a trailing `\`) is refused. |
| `merge.rules.when.only_in` | list | none | Every changed file matches one of these patterns. A pull request that moves a submodule never only touches these. `"@risky"` isn't allowed here, only in `touches`, and neither is any other pattern that starts with `@`: Mergepace refuses it. See [`@risky`](../../merge-rules.md) in the merge rules. A pattern Mergepace can't read (an unclosed `[`, a trailing `\`) is refused. |
| `merge.rules.when.max_lines` | whole number | none | Lines added and removed, at most this many. |
| `merge.rules.when.max_files` | whole number | none | Files changed, at most this many. |
| `merge.rules.when.labels` | list | none | The pull request has one of these labels. At most 20. |
| `merge.rules.when.ci` | `passing` or `not_passing` | none | Whether every check on the commit passed. |
| `merge.rules.when.alerts` | `none` or `some` | none | Whether the repository has open security alerts. |
| `merge.rules.when.opened_by` | `agent` or `person` | none | Who opened the pull request. It's an agent's when its branch has an agent prefix, its author is in `agents.authors`, or an agent claimed its task; anything else, and any fork's, is a person's. Anyone can open one that looks like a person's, so use `person` only to ask for more. |
| `merge.rules.when.outside_paths` | `true` or `false` | `false` | An agent's pull request changes files outside its task's `Paths:` line (plus the files its agents added to their claims). Its task is the issue it closes, the task it fixes or is part of, or else the one an agent claimed from another list. It never holds for a person's pull request, one that names no task, or a task that names no files (no `Paths:` line), and it always holds when Mergepace can't read the task's Paths just then, or when GitHub couldn't list every changed file. The merge rules check lists the files outside. |
| `merge.rules.then.kind` | text | none | What the rule requires: `agent_merges` (an agent may merge), `reviewer_agent` (a reviewer agent must approve this commit first), `people` (people must approve it) or `never` (nobody merges it through Mergepace). |
| `merge.rules.then.people` | whole number | none | With `people`: how many people must approve. From 1 to 10. |
| `merge.rules.then.reviewers` | whole number | `1` | With `reviewer_agent`: how many different reviewer agents must approve. From 1 to 5. |
| `merge.default` | outcome | from the preset | What applies when no rule matches. Its keys are the same as `then`'s. |
| `merge.default.kind` | text | from the preset | The requirement, as for `merge.rules.then.kind`. |
| `merge.default.people` | whole number | none | With `people`: how many people must approve. From 1 to 10. |
| `merge.default.reviewers` | whole number | `1` | With `reviewer_agent`: how many reviewer agents must approve. From 1 to 5. |
| `merge.reviewers` | list | none | GitHub accounts, often review bots such as `coderabbitai[bot]`, whose approval counts as a reviewer agent's. An account that isn't a bot counts only while it has write access to the repository. At most 20. |
| `merge.review.other_person` | yes or no | `false` | When on, an approval made through Mergepace counts only if it comes from someone other than the person who built the pull request. Mergepace finds the builders from the files their claims covered, not only from the branch and description. Their own GitHub reviews and `Review on` comments don't count. An agent's pull request that no claim leads to (by files, or by the task it names when that task's claim covers one of its files) needs a person's approval on GitHub. For a pull request with too many claims, Mergepace decides nothing and says so. Off means a solo owner's reviewer key counts. See [merge rules](../../merge-rules.md#the-custom-way-rules). |
| `merge.agent_checks` | yes or no | `false` | When on, a pull request merges only after an agent reported the checks it ran on its latest commit (`report_checks`) and every one passed (a check reported as not run here, `skipped`, counts once CI passes on that commit). It's added to what each rule asks, never instead of CI or approvals. No report, a failed check, or a server without a database means no merge. See [merge rules](../../merge-rules.md#agent-checks). |
| `merge.needs_no_tests` | list | none | Folders whose changes may merge with no tests, such as `docs/**` or `assets/**`. When no check at all ran on a pull request in the 15 minutes since its last push and every file it changes is in one of these folders, the rules count its tests as passing (before then it waits for tests, as checks may not have started yet); everything else the rules ask (a review, a person's approval) still applies. A pull request with any check (still running or failed), one that changes a risky file (even inside these folders, such as `docs/AGENTS.md`), or one GitHub couldn't list every file of, still needs tests. Each pattern must start with a folder name, not a wildcard, and stay out of folders that hold risky files, so `**`, `*.md` and `.github/**` are refused. At most 150. The server's minimum must list the same folders (`floor` under `lock`), and the default minimum lists none: until the server's file adds them, this changes nothing. Mergepace then merges it by itself too, once the rest of your rules allow it. Admins can also pick the folders in **Merging › Folders that need no tests**: adding one asks "Looser:" first, removing one saves at once with Undo. |
| `merge.queue` | text | `off` | Add the pull requests the rules allow to your code host's own merge queue instead of Mergepace merging each one: `github_merge_queue`, or `off`. It never changes what may merge, only how an allowed pull request merges. A name Mergepace has no queue for counts as `off`, and Setup says so. A repository's own value wins over the server's. Your CI and Mergepace's check must also run on the queue's events. See [merge queue](../../merge-queue.md). |
| `merge.train` | `auto` or `off` | `auto` | Mergepace's own merge train, for when your code host's queue isn't on: several ready pull requests are merged into one `mergepace/train/<n>` branch so CI tests them together. It never changes what may merge. Any other value is refused; a saved value Mergepace can't read counts as `off`. Change it in `.mergepace.yml`, or in **Merging › Speed**, under **Changed less often** (**Merge changes together**; for a workspace, on its **Defaults** page). `lock:` can lock it, or with `stricter` let repositories only turn it `off`. See [merge queue](../../merge-queue.md#when-your-code-host-has-no-queue-mergepaces-merge-train). |
| `merge.train_size` | whole number | `6` | The most pull requests in one merge train. From 2 to 20; a number outside that is refused, and leaving it out means 6. `lock:` can lock it. |
| `merge.trains_at_once` | `auto`, or a whole number from 1 to 4 | `auto` | How many merge trains may be tested at once. While a train is tested, the next ready pull requests are tested on top of it, as main will be once it merges; that train merges only after the one under it merged in full. A train starts on top only when 2 or more ready pull requests wait, no test job waits for a machine, and the first train isn't being tested apart. `auto` is at most 2; `1` is one train at a time. More trains use more test machines, never change what may merge. Any other value is refused; a saved value Mergepace can't read counts as `1`. Change it in **Merging › Speed** too, under **Changed less often** (**Groups tested at once**). `lock:` can lock it, or with `stricter` let repositories only lower it. See [merge queue](../../merge-queue.md#a-second-train-on-top-of-the-first). |
| `merge.max_per_hour` | whole number | `30` | Most agent pull requests that merge in an hour. From 0 to 1000; `0` means the default. The fix for main isn't held ([merge rules](../../merge-rules.md#how-many-pull-requests-mergepace-merges-an-hour)). |
| `merge.stop_after_break` | text | `until_green` | What happens after a merge breaks the default branch: `until_green` (merging stops until main is green again), `until_person` (until someone presses Resume merging) or `off` (a bad merge doesn't stop merging). The fix for main isn't held ([merge rules](../../merge-rules.md#when-mergepace-stops-merging-after-a-bad-merge)). |
| `merge.fresh_base` | yes or no | `yes` | When on, a pull request the rules allow waits before it merges while main has commits since its tests ran that change the same folders, until tests ran on the updated branch. `false` turns the wait off for every repository that doesn't set its own in **Merging › Speed** (under **Changed less often**, **Test again after main moved**). A value that isn't yes or no is refused, never read as off. The fix for main isn't held ([merge rules](../../merge-rules.md#only-on-a-fresh-base)). |
| `merge.approval_carries_over` | yes or no | `false` | When on, a reviewer's approval through Mergepace of an earlier commit still counts for a new commit that only merges the base branch in, when the pull request's own changes are the same, so no reviewer is started again. Tests must still pass on the new commit. A resolved conflict, any other new commit, or anything Mergepace can't tell means no carry-over. A repository's own value (**Merging › Whose approval counts**, under **Changed less often**) wins over the server's; a workspace that locks it or keeps it off "only stricter" keeps it off. A value that isn't yes or no is refused, never read as on ([merge rules](../../merge-rules.md#the-custom-way-rules)). |
| `merge.auto_revert` | yes or no | `false` | When on, Mergepace opens a pull request that reverts a merge of its own within a minute of main's tests failing on it, when they passed before it, it is the newest merge and nobody merged anything after it; it notifies the repository's writers and never opens two for one merge ([How to undo a merge](../how-to/undo-a-merge.md#undo-by-itself)). It writes to the repository, so it's off unless you turn it on. A repository's own value (**Merging › A merge breaks main**) wins over the server's; a workspace that locks it or keeps it off "only stricter" keeps it off. A value that isn't yes or no is refused, never read as on ([merge rules](../../merge-rules.md#undo-the-merge-by-itself)). |

```yaml
merge:
  rules:
    - name: Docs and tests
      when:
        only_in: [docs/**, "**/*_test.go"]
        ci: passing
      then:
        kind: agent_merges
    - name: Everything else
      then:
        kind: reviewer_agent
        reviewers: 1
  default:
    kind: people
    people: 1
```

### pr_checklist

The pull request checklist on the merge rules check. From the files a pull
request changes, it says when it changes code but no test file, no docs file,
or (once you name your change-note files) no change note, with the next step.
It is only a reminder: it never holds a merge or changes what the merge rules
decide, and Mergepace reads nothing more from GitHub for it. The defaults fit
most repositories in any language, so most people set nothing. See
[the pull request checklist](merge-rules-in-detail.md#pull-request-checklist).

| Key | Type | Default | What it does |
|---|---|---|---|
| `pr_checklist.enabled` | yes or no | `true` | `false` turns the whole checklist off. |
| `pr_checklist.tests` | yes or no | `true` | The line for code changed with no test file. |
| `pr_checklist.docs` | yes or no | `true` | The line for code changed with no docs file. |
| `pr_checklist.change_note` | yes or no | `true` | The line for code changed with no change note. It shows only once `change_note_files` lists a pattern. |
| `pr_checklist.code_files` | list | the source files of common languages (`**/*.go`, `**/*.py`, `**/*.js`, `**/*.ts`, `**/*.rb`, `**/*.java`, and more) | Which changed files count as code. |
| `pr_checklist.test_files` | list | `**/*_test.*`, `**/*.test.*`, `**/*.spec.*`, `**/*_spec.*`, `**/test_*`, `**/tests/**`, `**/test/**`, `**/spec/**`, `**/__tests__/**` | Which changed files count as tests. |
| `pr_checklist.docs_files` | list | `docs/**`, `**/*.md`, `**/*.mdx`, `**/*.rst` | Which changed files count as docs. |
| `pr_checklist.change_note_files` | list | none | Which changed files count as a change note, such as `CHANGELOG*`. With none, there is no change-note line. |

A file counts first as a change note, then as a test, then as docs, and only
then as code. Patterns use `**` for any number of folders, as elsewhere in
this file. An empty list (`[]`) matches nothing. Each list holds at most 100
patterns of at most 300 characters; Mergepace refuses a list it can't use and
tells you the key, and a saved one it can't read counts as the default.

It is also a level setting ("Pull request checklist"): each key left out
follows the level above, and a workspace can lock it so the
levels below can't change it.

```yaml
pr_checklist:
  docs: false
  change_note_files: [CHANGELOG.md]
```

### lock

`lock:` is set only in the server's own `.mergepace.yml`, never in a
repository's file. It stops repositories from changing a server setting, or
lets them change it only to be stricter. Leave it out to get the defaults:
merge rules only stricter than the server's minimum, every other setting
open. Read [the merge rules](../../merge-rules.md) for what stricter means.

| Key | Type | Default | What it does |
|---|---|---|---|
| `lock.merge.mode` | `open`, `locked` or `stricter` | `stricter` | Under `lock:`, the merge rules. `stricter` keeps the server's minimum: repositories' rules may only be stricter than it. `open` turns the minimum off. `locked` makes every repository use the server's own rules. |
| `lock.merge.floor` | rules, `default`, `agent_checks` and `needs_no_tests` (not `queue`) | the minimum | Only with `stricter`: the server's minimum, the same rules as `merge.rules`. Leave it out to keep the default minimum: failing tests block every merge. Its `needs_no_tests` caps every repository's: a repository can use only those folders, or fewer. |
| `lock.<setting>.mode` | `open` or `locked` | `open` | Under each setting's name, such as `label`, `sources`, `aim_hours`, `claim_minutes`, `instructions`, `launchers`, `agent_rules`, `references`, `kinds`, `merge.train_size`, `recovery.helper` and `recovery.after_minutes`: `locked` stops repositories from changing it. |
| `lock.<setting>.mode` (stricter allowed) | `open`, `locked` or `stricter` | `open` | The same for `agents`, `risky_files`, `reviewers`, `agent_detection`, `start_budget`, `starts_paused`, `mode`, `routing.one_at_a_time`, `routing.folders_first`, `skills_only`, `tasks.planner_tasks`, `prompts.about_code`, `save_work`, `leftover_branches`, `ci.rerun_failed_on_main`, `ci.trusted_statuses`, `suggestions.apply`, `suggestions.ranges`, `merge.train`, `merge.trains_at_once`, `recovery.mode`, `recovery.actions_a_day` and `recovery.checks_a_month`, which can also be `stricter`: repositories may change them only in the stricter direction (for `routing.one_at_a_time`, only add files; for `routing.folders_first` and `skills_only`, only turn it on; for `tasks.planner_tasks`, only move towards `planner`; for `prompts.about_code` and `save_work`, only turn it `off`; for `leftover_branches`, only turn it `off` or wait longer; for `ci.trusted_statuses`, only keep fewer of the server's pairs; for `suggestions.apply`, only move towards `ask`; for `suggestions.ranges`, only narrow each range; for `merge.train`, only turn it `off`; for `merge.trains_at_once`, only lower it; for `recovery.mode`, only move towards `off`; for the recovery numbers, only lower them). |

A setting name that Mergepace doesn't know is refused, and it lists the names
it does know.

## Starting agents and running checks

### launch

| Key | Type | Default | What it does |
|---|---|---|---|
| `launch.start_event` | yes or no | `false` | Lets Mergepace start a CI workflow in the repository, for launchers that start agents that way. It writes to the repository's CI, so it is off by default. |

### revert

An old `revert:` section is ignored, whatever is in it, and the rest of the file counts. To have Mergepace undo a merge that breaks main, use [`merge.auto_revert`](#merge).

### handoff

| Key | Type | Default | What it does |
|---|---|---|---|
| `handoff.open_pull_request` | yes or no | on where agents may take tasks | When a builder pushed its work but couldn't open the pull request, Mergepace opens it itself: from the branch it saved for the task to the default branch, titled with the task and closing it. Only a branch a builder handed over: the branch of a run that stopped partway may be half-done, so the next builder continues it instead. It tries at once, then again after the repository's next events (at most once a minute), or at most every 10 minutes with no event, 5 times in all. The GitHub App needs pull requests set to read and write. Where nobody set it, it is on in **Hand out work** and **Full**, and off in **Watch only**; a repository is told first: **Needs you** shows a notice with **Turn off**, and nothing is opened there until 24 hours after that notice, or until someone presses **Keep it on**. `false` in this file, or in a repository's own `.mergepace.yml`, keeps it off, but doesn't undo an "on" someone picked on the page; a file Mergepace can't read counts as off. When off, the next builder opens it ([A pushed branch with no pull request](../troubleshooting.md#handoff-pending)). It is also under **Merging › An agent can't open its pull request** (**Open it for the agent?**), where "off" is saved as off; a settings file that turns it on wins. |

## Branch updates

| Key | Type | Default | What it does |
|---|---|---|---|
| `branch_updates` | `on` or `off` | `on` | When `on`, Mergepace merges the default branch into an agent's pull request itself when only that branch moved under it, or when its tests failed while main was failing and main passes again (at most three pull requests each time), once per commit. It pushes the merge commit with the Mergepace GitHub App, which needs write access to contents and pull requests. If GitHub refuses (a conflict, or a new push), a builder is started as usual. When `off`, a builder does it. Any other value counts as `off`. Where nobody set it, it is on, and a repository is told first: **Needs you** shows a notice with **Turn off**, and nothing is pushed there until 24 hours after that notice, or until someone presses **Keep it on**. It is also under **Merging › A change falls behind or conflicts**, where "off" is saved as off. |

## Docs and release notes

### docs_tasks

| Key | Type | Default | What it does |
|---|---|---|---|
| `docs_tasks` | `on` or `off` | `off` | When `on`, a merge that changes a path in `docs.watch` but none of `docs.paths` gets a docs task. It also needs `docs.watch` set. Any other value counts as `off`. |

### docs

| Key | Type | Default | What it does |
|---|---|---|---|
| `docs.paths` | list | `docs/**`, `README*` | The docs. Up to 20 patterns. |
| `docs.watch` | list | none | The paths whose changes need docs. Up to 20 patterns. Docs tasks wait until this is set. |

### release_notes

| Key | Type | Default | What it does |
|---|---|---|---|
| `release_notes` | text | `off` | When to write release notes: `off`, `weekly`, or `every_N_merges` with N from 5 to 200 (for example `every_20_merges`). Any value Mergepace can't read counts as `off`. |
| `release_notes_path` | text | `CHANGELOG.md` | The one file the release notes go in. |

## Usage numbers

### usage.weights

Usage weights turn each kind of token into the one usage number. You need
this only if you compare tools that count tokens differently. Leave it out
to use the defaults.

Each row is named after the source a tool reports. Use `default` for the
row that applies to sources without a row of their own.

| Key | Type | What it does |
|---|---|---|
| `usage.weights.<source>.read` | number, 0 to 100 | What one token read counts for. |
| `usage.weights.<source>.cache_write` | number, 0 to 100 | What one token written to the cache counts for. |
| `usage.weights.<source>.cache_read` | number, 0 to 100 | What one token read from the cache counts for. |
| `usage.weights.<source>.written` | number, 0 to 100 | What one token written counts for. |
| `usage.weights.<source>.reasoning` | number, 0 to 100 | What one reasoning token counts for. |

A source name is 1 to 40 characters: lower-case letters, digits, `.`, `_`
or `-`. A weight you leave out comes from the `default` row, then from the
defaults.

```yaml
usage:
  weights:
    default:
      cache_read: 0.1
    my-tool:
      written: 2
```

## Privacy and terms pages

### privacy_file and terms_file

Only for whoever runs a server, and only in the server's own file. Each is
the path of a text file (Markdown works) that the server shows at `/privacy`
or `/terms`, with links to it from sign-in and every page's footer. Leave it
out for no page and no link: most servers set neither. See
[Hosting](../../hosting.md).

| Key | Type | Default | What it does |
|---|---|---|---|
| `privacy_file` | file path | none | The text of `/privacy`. The page also links to [What Mergepace keeps](../what-mergepace-keeps.md). |
| `terms_file` | file path | none | The text of `/terms`. |

A file that is missing, empty, bigger than 256 KB or can't be read stops the
server at start, saying which one. Files are read once at start.

## Retention

### retention

Only for whoever runs a server, and only in the server's own file. How long
Mergepace keeps raw history: events, agent starts, and usage reports,
reservations and assumed rows. Old rows are deleted once a day, in small
batches, on one server copy at a time, and the log says how many went.
Statistics keep their own limits. Leave it out for the default: most servers
never set it.

| Key | Type | Default | What it does |
|---|---|---|---|
| `retention.raw_days` | whole number, 90 to 730 | 400 | Days raw history is kept. A value outside the range stops the server at start, saying what to fix. Once the events table is over 5 GB, the server logs a line once a day that names this setting. |

```yaml
retention:
  raw_days: 400
```

## Rules for agents

### agent_rules

Only the server's own file counts. Short rules, each with a title, that
Mergepace sends to every agent with each task and with `can_merge` and
`approve_pr`, before each repository's own rules. Leave it out for the five
starter rules; `agent_rules: []` sends none. See
[Rules for agents](../../agent-rules.md).

| Key | Type | Default | What it does |
|---|---|---|---|
| `agent_rules.title` | text, one line, up to 120 characters | the starter rules | The rule's title. |
| `agent_rules.roles` | list of `builder`, `reviewer`, `planner`, `improver` | every role | Who the rule is for. Leave it out for every role. A rule for `planner` or `improver` goes only into that role's start instructions (`start_info`); a rule for `builder` or `reviewer` also goes with each task and merge answer. Any other name stops the server at start, except `reviewer/` or `builder/` and the name of a kind of work, such as `reviewer/database`. |
| `agent_rules.text` | text, up to 2,000 characters with its title | the starter rules | The rule itself. At most 10 rules and 4,000 characters in all; a file over a limit stops the server at start, saying what to shorten. |
| `agent_rules.id` | `p` and a number, like `p1` | none | Makes the rule a principle, one that is checked, and names it. Write it by hand: Mergepace doesn't write this file, so it can't number it. Each principle needs its own; a missing, repeated or unreadable one stops the server at start, saying which rule and what to write. Repositories see it as `server:p1`, read only. |
| `agent_rules.checked_by` | `reviewer`, `rule` or `both` | none | How the principle is checked. Needed when any other principle key is set. |
| `agent_rules.when_fails` | `advise`, `warn`, `block_merge` or `send_back` | `warn` | What happens when it fails. Repositories can only make it stricter. |
| `agent_rules.applies_to` | list of file patterns | every file | The files the principle looks at. |
| `agent_rules.except_in` | list of file patterns | none | The files it skips. |
| `agent_rules.references` | list of references, like `git:acme/app:handbook.md` | none | Documents from this file's `agent_references` the principle points to, at most 5. Agents read one only when their task touches `applies_to`. One not listed in `agent_references` stops the server at start. |
| `agent_rules.check.kind` | `max_lines`, `max_files`, `touches`, `only_in`, `outside_paths`, `code_without_tests`, `code_without_docs` or `adds_pattern` | none | The rule check, for `checked_by: rule` or `both`. |
| `agent_rules.check.max` | whole number | none | The limit for `max_lines` and `max_files`. |
| `agent_rules.check.paths` | list of file patterns | none | The files for `touches`, `only_in` and `code_without_docs`. |
| `agent_rules.check.pattern` | text | none | The text `adds_pattern` looks for in added lines. |
| `agent_rules.check.regexp` | yes or no | `false` | Reads `pattern` as a regular expression, not plain text. |
| `agent_rules.check.pairs` | list | none | Pairs of file patterns for `code_without_tests`. |
| `agent_rules.check.pairs.code` | file pattern | none | The code files of a pair, like `**/*.go`. |
| `agent_rules.check.pairs.test` | file pattern | none | The test files of that pair, like `**/*_test.go`. |
| `agent_rules.check.applies_to`, `agent_rules.check.except_in` | list of file patterns | none | Not allowed: a principle's own `applies_to` and `except_in` are used, and setting these stops the server at start. |

```yaml
agent_rules:
  - title: No vendor names outside adapters
    text: Vendor names appear only inside their adapter's package.
  - title: Open follow-up issues
    text: List what you left alone as follow-ups in the pull request.
    roles: [builder]
  - title: Keep pull requests small
    text: Split a change that grows past 400 lines.
    id: p1
    checked_by: rule
    when_fails: block_merge
    check: {kind: max_lines, max: 400}
```

### agent_references

Only the server's own file counts. Documents the server's rules point to,
read and pinned by Mergepace and kept in its database. None by default. See
[Rules for agents › References](../../agent-rules.md#references-documents-your-rules-point-to).

| Key | Type | Default | What it does |
|-----|------|---------|--------------|
| `agent_references.source` | the name of a doc source, like [`web`](../../doc-sources/web.md) or [`git`](../../doc-sources/git.md) | none | Where the document is. A name this server doesn't read from stops the server at start, listing the ones it does. |
| `agent_references.address` | text, one line, up to 1,000 characters | none | The document's address in its source, as the doc source's page shows. One the source can't use stops the server at start, saying what a good one looks like. |
| `agent_references.title` | text, one line, up to 120 characters | none | The name agents see. Mergepace never reads it from the document. |
| `agent_references.kind` | `skill`, or left out for a document | none (a document) | `skill` makes the reference a skill: a `git` folder with `SKILL.md` at its top that teaches agents one kind of work. Text files only, at most 50 files and 2 MB. A skill may also come from any public repository: then each new version is held until a person accepts it, even after a push to a protected branch, and it stops being read once the repository turns private. In the server's file, this holds for every skill from a public repository, your workspace's own included. Agents get the skills for their role with each task. |
| `agent_references.name` | lowercase letters, digits and hyphens, up to 64 characters | none | Skills only: the skill's name, usually its folder's name. It is its title when it has none. Two skills with the same name at one level stop the server at start. |
| `agent_references.when` | text, one line, up to 200 characters | none | Skills only: when agents should use it, like "Before fixing any bug or failing test". |
| `agent_references.roles` | list of `builder`, `reviewer`, `planner`, `improver` | none (every role) | For a skill: the roles that get the skill. For a document: the roles it is a must-read for (it counts only with `must_read`). |
| `agent_references.must_read` | `true` or `false` | `false` | `true` makes it one agents must read: a skill or a document they always get, at the version below. Any level can mark one, and a lower level can add one but never take a mark off one set above. Taking the mark off, or marking it for fewer roles or files, is looser: Mergepace lists a "Looser:" line first. Agents are told to read these first. See [Rules for agents › Must-read](../../agent-rules.md#must-read-skills-and-documents). |
| `agent_references.version` | `follow` or `stay` | `follow` | `follow` follows the source, as every reference does: a push to a protected branch with required reviews moves it, other changes wait for a person to accept them. `stay` stays on the version read: a newer one is only offered, and nothing moves until a person takes it. Any other value stops the server at start. |
| `agent_references.files` | list of paths, as in a principle's `applies_to` | none (every task) | With `must_read`: only tasks that touch one of these files must read it. At most 20 patterns. |
| `must_read.not_received` | `block_merge`, `send_back` or `warn` | `send_back` | What happens when an agent didn't read a must-read skill or document: `send_back` sends the work back to the agent, `block_merge` also holds the merge until an admin waives it, `warn` only shows a line. One choice for each level (server, workspace, project, repository), set here or through the settings API. A level set as `stricter` above lets the levels below move only towards `block_merge`. Moving towards `warn` is looser: Mergepace lists a "Looser:" line first. A value Mergepace can't read counts as `block_merge`. See [Rules for agents › Must-read](../../agent-rules.md#must-read-skills-and-documents). |

At most 10 references, skills included, each document once; more stops the server at start.

```yaml
agent_references:
  - source: web
    address: https://docs.example.com/handbook
    title: Engineering handbook
  - source: git
    address: acme/skills:systematic-debugging
    kind: skill
    name: systematic-debugging
    when: Before fixing any bug or failing test
    roles: [builder]
  - source: git
    address: acme/handbook:guides/database.md
    title: Database guide
    must_read: true
    version: stay
    roles: [builder, reviewer]
    files: [internal/store/**]
```

### kinds

Kinds of work: a reviewer of its own for some files (Database, Security,
Design, …), and what builders are told before they change those files.
None by default, and an update never turns one on. The list adds up: a
repository gets the server's kinds, its workspace's and its own, at most 8
in all. A lower level can add a kind, or make one stricter by listing it
again under the same name (more files or labels, needed instead of advice
only, a strong agent), but never take one away or change the text a level
above wrote. In the server's file this is the list every repository starts
from. A repository sets its own in **Agents › Builders** or **Agents ›
Reviewers**, under **Kinds of work**; it and a workspace can also use the
[settings API](agent-tools-and-api.md) (`/api/v1/levels/settings/kinds`).
`lock:` can lock it, as for `agent_rules`: the kinds a level below already
has keep counting, and it can remove them but not add or change one.
Turning a kind off, making it advice only, no longer reviewing, a smaller
agent and taking files or labels away are looser: Mergepace lists a
"Looser:" line first. A saved list that fails these checks counts as the
strictest it can be read as: every kind kept and needed. A pull request
that calls a kind gets a reviewer run of that kind beside the general one,
and a builder gets the kind's text with a task on its files.

| Key | Type | Default | What it does |
|---|---|---|---|
| `kinds.name` | text, up to 60 characters | none | The kind's name, like `Database`. Two kinds with the same name at one level stop the server at start. |
| `kinds.files` | list of file patterns | none | The files that call it, like `**/migrations/**`. `**` calls it on every pull request. A kind needs files or labels. |
| `kinds.labels` | list of labels | none | The pull request and task labels that call it. |
| `kinds.text` | text, up to 1,500 characters | none | What its reviewer looks for. Needed unless `no_review` is `true`. |
| `kinds.size` | `standard` or `strong` | none | The agent its review needs. Needed unless `no_review` is `true`. |
| `kinds.advice` | `true` or `false` | `false` | `true` makes its review advice only: it writes what it found and holds nothing. `false`: its approval is needed, on top of what the merge rules ask. |
| `kinds.no_review` | `true` or `false` | `false` | `true` for a kind that only tells builders, like Bug fix or Clean-up. |
| `kinds.builders.on` | `true` or `false` | `false` | Tell builders this kind's text with tasks on its files. |
| `kinds.builders.text` | text, up to 1,500 characters | none | What builders are told. Needed when `on` is `true`. |
| `kinds.builders.size` | `standard` or `strong` | none | The least size of agent its tasks need; it can raise a task's size, never lower it. |
| `kinds.builders.connection` | text, up to 100 characters | none | The team's connection to try first for its tasks. An order, not a condition. |

```yaml
kinds:
  - name: Database
    files: ["**/migrations/**", "**/*.sql"]
    text: Locks on large tables. Can the old version still run beside it? Is there a way back?
    size: strong
    builders:
      on: true
      text: "The old version still runs beside a migration: add first, remove in a later one."
```

## Private networks

### outbound

Only for whoever runs a server on a private network, and only in the
server's own file: a repository's file may carry it, but the server never
reads it from there. By default Mergepace calls only public `https://`
addresses for the addresses people type in (launcher URLs, trackers,
notifiers), and uses no proxy. `outbound` lets it call some private
addresses, or send those calls through a proxy. Leave it out to keep the
default: most servers never set it. It doesn't change how Mergepace reaches
the code host or `MERGEPACE_URL`.

| Key | Type | Default | What it does |
|---|---|---|---|
| `outbound.allow` | list of ranges (`10.0.0.0/8`), addresses (`10.1.2.3`) or host names | none | Private addresses Mergepace may call. A host name allows the private addresses it points to, except link-local (`169.254.0.0/16`, `fe80::/10`) and cloud metadata addresses (`169.254.169.254`, `fd00:ec2::254`): to call one of those, list its address or range. At most 100 entries; no `*`, and no range that covers every address. |
| `outbound.proxy` | `http://` or `https://` address | none | A proxy every such call goes through. Mergepace still checks each address first and asks the proxy for that address, never the name. A user name and password in it are sent to the proxy and never shown. |

Calls still need `https://`, never follow redirects and still refuse every
other private address. When either key is set, the server's Setup shows it
as a "Looser:" row. A value Mergepace can't read stops the server at start,
saying what to fix. A launcher URL or digest address on an allowed address
is accepted when it's saved, as its calls are. A launcher URL at `localhost`
is accepted only when `localhost` itself is listed.

```yaml
outbound:
  allow: [10.20.0.0/16, tracker.corp.example]
  proxy: http://proxy.corp.example:3128
```

## Limits per workspace

### org_limits

Only for whoever runs a server many organizations share, and only in the
server's own file: a repository's file may carry it, but the server never
reads it from there. Each workspace (the repository owner) can add at
most this many. Leave it out to use the defaults; most servers never set
it. A cap only refuses adding more: lowering one keeps what a
workspace already has. See [Hosting](../../hosting.md) for what counts.

| Key | Type | Default | What it does |
|---|---|---|---|
| `org_limits.repositories` | whole number, 1 to 1,000,000 | `500` | Repositories with Mergepace on, over all the GitHub organizations and accounts linked to the workspace. See [Hosting](../../hosting.md). |
| `org_limits.keys` | whole number, 1 to 1,000,000 | `300` | Worker and agent access keys not cancelled. |
| `org_limits.launchers` | whole number, 1 to 1,000,000 | `50` | Launchers across the workspace's repositories. |
| `org_limits.waiting_slots` | whole number, 1 to 1,000,000 | `1000` | Worker slots waiting at once across the workspace's repositories. Each repository's own 100 still applies on top. See [Hosting](../../hosting.md). |
| `org_limits.calls_per_minute` | whole number, 1 to 1,000,000 | `1500` | API and connector calls a minute across the workspace's keys and people. Each key's and person's own 120 still applies on top. See [Hosting](../../hosting.md). |
| `org_limits.new_orgs_per_day` | whole number, 1 to 1,000,000 | `10` on the hosted server, no cap otherwise | Workspaces that may start using the server in one UTC day. Past it, a new workspace is told "No more new workspaces today. Try again tomorrow." Workspaces already in are never refused by it. For the whole server: not allowed under `orgs`. See [Hosting](../../hosting.md). |
| `org_limits.orgs_per_account` | whole number, 1 to 1,000,000 | `5` on the hosted server, no cap otherwise | Workspaces one person may make. Past it, their next one is refused with "You have made 5 workspaces, the most this server allows each person. Delete one you no longer use, or ask whoever runs this server for more." For the whole server: not allowed under `orgs`. See [Hosting](../../hosting.md). |
| `org_limits.merges_per_month` | whole number, 1 to 1,000,000 | no cap | Agent pull requests each workspace may merge in one calendar month (UTC). Merges into public repositories don't count. At the cap the workspace keeps its full pace for 7 more days; after that, new work starts at the Low pace (2 agents at once, 10 starts a day, 1 reviewer, or the repository's own values when smaller) until the month ends. Merges, reviews and fixes never stop. A plan provider's plan for the workspace replaces this cap (see [How to sell plans on a shared server](../how-to/plan-providers.md)). Each merge counts once, saved as it happens, so a restart starts from the saved count. |
| `org_limits.orgs.<source>.repositories` | whole number, 1 to 1,000,000 | the one above | One workspace's own cap, higher or lower. `<source>` is its name. |
| `org_limits.orgs.<source>.keys` | whole number, 1 to 1,000,000 | the one above | As above, for keys. |
| `org_limits.orgs.<source>.launchers` | whole number, 1 to 1,000,000 | the one above | As above, for launchers. |
| `org_limits.orgs.<source>.waiting_slots` | whole number, 1 to 1,000,000 | the one above | As above, for waiting worker slots. |
| `org_limits.orgs.<source>.calls_per_minute` | whole number, 1 to 1,000,000 | the one above | As above, for calls a minute. |
| `org_limits.orgs.<source>.merges_per_month` | whole number, 1 to 1,000,000, or `unlimited` | the one above | As above, for merges a month. `unlimited`: this workspace has no monthly merge cap. |

A misspelt name, a 0 or a value outside 1 to 1,000,000 stops the server at
start, saying what to fix.

```yaml
org_limits:
  keys: 300
  merges_per_month: 200
  orgs:
    fabrikam: {repositories: 2000}
    contoso: {merges_per_month: unlimited}
```

### plans

Only for whoever sells plans on a server many organizations share, and
only in the server's own file: a repository's file may carry it, but the
server never reads it from there. Leave it out and nothing about plans
appears. See [How to sell plans on a shared server](../how-to/plan-providers.md).

| Key | Type | Default | What it does |
|---|---|---|---|
| `plans.provider` | text | none | The plan provider adapter the server sells plans through, by the name it registers. A workspace's plan from it then replaces `org_limits.merges_per_month` for that workspace. A name that isn't a provider's (lower-case letters, digits, `-` or `_`) or that no adapter registered stops the server at start, saying what to fix. |

```yaml
plans:
  provider: acme-billing
```

## Alerts

### alerts

| Key | Type | Default | What it does |
|---|---|---|---|
| `alerts.issue` | yes or no | `false` | Turns on the status issue in the repository. Only the repository's own file on its default branch turns it on. |

```yaml
alerts:
  issue: true
```

## Flaky tests

### flaky

| Key | Type | Default | What it does |
|---|---|---|---|
| `flaky.issues` | yes or no | `false` | Opens one task issue, "Flaky test: [name]", for each test that fails and then passes on the same commit. Later times add at most one comment a day. Mergepace closes the issue of a quarantined test once it is fixed, and opens the same issue again if the test is flaky again (see [Quarantined tests](../../ci.md#quarantined-tests)). It writes to the repository, so it is off by default and needs the GitHub App's **Issues: read and write**. Turn it on in the repository's own file on its default branch, or in **Merging › Tests fail at random** (**Make a task for each one?**), which needs GitHub issues as a place tasks come from. A file that turns it on wins. |

```yaml
flaky:
  issues: true
```

## Deploys

### deploy

Mergepace tells whether the newest commit on your default branch is
deployed, and tells people with write access when it still isn't an hour
after its tests passed (only where a deploy has followed in the last 7
days). It needs one of two things:

- the Mergepace GitHub App's **Deployments: read** permission, when GitHub
  lists your deploys under **Deployments** (for example a workflow job with
  an `environment:`): Mergepace reads those, with the environment's
  address. If your app doesn't have it yet, the owner adds it on the app's
  settings page and accepts it on the installation. Without it, Mergepace
  sees no deploys and never alerts;
- or `deploy.workflow` below, for deploys GitHub doesn't list there.

The job that deploys doesn't count as your tests, so a deploy that fails
or waits for an approval still starts the hour. It only reads; it never deploys.

| Key | Type | Default | What it does |
|---|---|---|---|
| `deploy.workflow` | workflow file name | none | The workflow in `.github/workflows/` that deploys your default branch (a file name such as deploy.yml), for deploys GitHub doesn't list under **Deployments**. Its runs then count as the deploys (runs that were skipped don't), and they don't count as your tests. Only the repository's own file on its default branch counts. If the file isn't there (a mistyped name, say), Setup shows "deploy.workflow names a file this repository doesn't have" and deploy alerts stay off until it names a workflow file in `.github/workflows/`. |

```yaml
deploy:
  workflow: deploy.yml
```

## Code hosts

Only in a server's file, not a repository's. Not set, Mergepace uses
github.com only: change nothing. A host that isn't listed can't be used. Each
entry is one host; nothing uses a second host yet. See
[Listing hosts](../../hosting.md#listing-hosts) for an example.

| Key | Type | Default | What it does |
|---|---|---|---|
| `hosts.kind` | `github` or `gitlab` | none (needed) | The kind of host. `github` with no `hosts.url` is github.com. |
| `hosts.url` | address starting with `https://` | github.com for `github` | The host's address. List each address once. |
| `hosts.app_id` | text | none | The ID of the host's OAuth app, for kinds that sign in with one (`gitlab`). |
| `hosts.secret_env` | environment variable name | none | The *name* of the variable that holds the OAuth app's secret, never the secret itself. Mergepace refuses to start if a secret is written in the file. |
| `hosts.early` | `true` or `false` | `false` | The host isn't open to everyone yet, for kinds that sign in with an OAuth app (`gitlab`): the Sign in page has no button for it, only a line for people who signed in with it before. |

```yaml
hosts:
  - kind: github
  - kind: gitlab
    url: https://gitlab.com
    app_id: 4f1c0e
    secret_env: GITLAB_OAUTH_SECRET
```

## Sign-in for documents

Only in a server's file, not a repository's. Not set, no document source
connects with a button: Google Docs asks for a service account's key
instead. Each entry is the OAuth app a source's **Connect with Google** (or
its like) signs in with; how to make one is on the source's page
([Google Docs](../../doc-sources/googledocs.md#for-whoever-runs-the-server)).

| Key | Type | Default | What it does |
|---|---|---|---|
| `doc_sign_in.source` | `googledocs` | none (needed) | The document source it signs in to. List each once. |
| `doc_sign_in.app_id` | text | none (needed) | The OAuth app's client ID. |
| `doc_sign_in.secret_env` | environment variable name | none (needed) | The *name* of the variable that holds the app's secret, never the secret itself. An entry whose variable isn't set is left out, saying so in the log. |

```yaml
doc_sign_in:
  - source: googledocs
    app_id: 1234567890-abc.apps.googleusercontent.com
    secret_env: GOOGLE_DOCS_SECRET
```

## Workspaces

### orgs

Only in a server's file, not a repository's. Most servers leave it out and
make workspaces and projects on the pages. List them here when you want
the file to say how they're set up; for what it lists, the file wins over the
pages.

| Key | Type | Default | What it does |
|---|---|---|---|
| `orgs.name` | text, 1 to 60 characters | none (needed) | The workspace's name, unique on the server whatever the letter case. |
| `orgs.slug` | lower case letters, digits and single dashes | made from the name | Its address, `/w/<slug>`. Give the address of a workspace that already exists to take it over: it is renamed, and keeps its settings and projects. |
| `orgs.accounts.owner` | login | none (needed) | A code account linked to the workspace: a GitHub organization or personal account, or a GitLab group. Never its ID: Mergepace learns that from the host. |
| `orgs.accounts.host` | a host from `hosts:` (`github.com`) | the one host listed | Where the account is. Needed only when `hosts:` lists more than one. |
| `orgs.projects.name` | text, 1 to 60 characters | none (needed) | A project in the workspace. |
| `orgs.projects.repos` | list of `owner/name` | none | The project's repositories. Each must belong to one of the workspace's accounts, and all of a project's repositories to the same account: list each account's repositories in its own project. |

```yaml
orgs:
  - name: FABRIKAM
    accounts:
      - owner: mergepace
      - owner: octo-owner
    projects:
      - name: Mergepace
        repos: [mergepace/mergepace, mergepace/site]
```

What happens at each start:

- **Accounts.** An account Mergepace already knows is linked at once. One it
  hasn't seen yet waits until the app is installed there (or Mergepace reads
  one of its repositories), then it is linked; until then nothing is served
  or inherited through it. Waiting accounts are kept in the database, so a
  restart doesn't lose them. Mergepace never asks the host about them at
  start.
- **Workspaces.** One with the same address, or else the same name, is
  used; else the workspace Mergepace made for one of the listed accounts
  is renamed (its settings and projects stay); else a new one is made.
- **Projects.** A project in the file replaces the project of the same name
  in that workspace: its repositories become exactly the file's list. A
  repository listed here leaves any other project. Projects made on the pages
  that the file doesn't list are kept. A project you take out of the file
  stays as it is, as a normal project. A repository Mergepace doesn't know
  yet joins once it does.

The server refuses to start, with a sentence that names what to change, when
an account is listed under two workspaces, when a project lists a
repository whose account isn't listed under its workspace, when a
project lists repositories from two accounts, or when a repository is in
two projects. If the database can't follow the file (an account is linked
to a workspace that has its own settings, another workspace has the
name, or the workspace's project of that name holds another account's
repositories), the server starts but changes nothing, and its
log says what to change.

## Example: a small team

```yaml
agents:
  branch_prefixes: [claude/]
tasks:
  label: agent-ready
pace:
  max_agents: 3
merge:
  preset: small_changes
  review:
    other_person: true
```

Next: [Command line](command-line.md) and
[Agent tools and API](agent-tools-and-api.md).

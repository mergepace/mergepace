# One question per page (approved 2026-12-26)

**Status: approved (owner, 2026-12-26).** `preview.html` beside this file is a working copy of every page; its names and numbers are examples.

## Why
Owner, 26 Dec: important features are hidden under Rules, nobody can tell what each setting does or whether it is needed, and the workspace pages are all over the place. "As lean and easy to use as possible."

## Decided by the owner (26 Dec)
One question per page · projects become groups on the workspace Home, no tab · merge duplicates and hide what few people can judge · all four groups of hidden features matter · the same ideas on every page.

**Not here:** new merge behaviour or new limits. Today keeps "The line" (approved 24 Dec).
**Never:** a value that gets looser because it moved; a setting a person changed that stops applying or can't be seen.

**Ways considered:** one question per page (picked: one more tab, most work) · keep four tabs (the Agents page gets too long) · a Features page on top of today's pages (fast, but the mess stays).

## Rules for every page
1. **One question**, written under the title. What doesn't answer it goes elsewhere.
2. **A thing is a row** (on Work, a card): name, one line, its value. The whole row is the button. No fold called Customize, More or Advanced.
3. **A row opens a side panel** with its own address. You never lose your page. Escape closes it; the keyboard goes into the panel and back to the row.
4. **A panel** has at most 4 choices, one already picked, then one button. Under it, "Changed less often" lists the rare values that belong to it.
5. **Everything on can be turned off** in the same panel. The row always says the choice in force, and the panel opens on it.
6. **Everything saved has Undo, except what can't be undone.** That one has a red button and no Undo. Deleting a workspace or account also asks for its name.
7. **One Needs-you number.** The bar, Today, the workspace Home and Needs you count the same saved list. An item says why, and is answered where it shows. A looser answer says "Looser:".
8. **Everything has one home.** No page is only a list of links.
9. **Find reaches everything:** features, rare values, things to do, tasks, people, repositories. Empty, it lists where you can go. It is a box of its own in the top bar, opened by Ctrl K (⌘ K on a Mac) from every page; changing repository has its own button.
10. **Every page has these states:** first day, nothing to show, member, kept in a file, GitHub not answering, loading, paused, away.
11. **Plain words:** tests, not CI; change, not commit. Light and dark, computer and phone.

## Pages
A repository has six pages, and all six are tabs, the Report last (owner, 28 Dec).

| Page | Question | Holds |
|---|---|---|
| Today | What needs you, and is everything moving? | Needs you, On the way to main, Pause everything, Go away, This week |
| Work | What is being done, and where do tasks come from? | Add a task; where tasks come from and their order, on one line; the board |
| **Agents** (was Team) | Who works here, and how much may they do? | Who does what, How much, Set up |
| **Knowledge** (new) | What do agents read before every task? | House rules, Documents and skills, Decisions, Your code |
| **Merging** (was Rules) | How careful before a change joins main, and what when it goes wrong? | Your choices, When something goes wrong, For engineers |
| Report | How did the week go, and what could be better? | 7 rows that open their details |
| **Needs you** (was Notifications) | What waits for you, everywhere? | The items, by repository, with their buttons |
| Settings | What reaches you, and how do you sign in? | You (what reaches you, how you sign in, your plan), help. One line leads to the repository's page |
| Repository's Setup page (`/r/{owner}/{name}/setup`; owner, 31 Dec) | What is left to set up here, and how do I stop? | Setup, What changed here, Download its data, Stop using Mergepace. No tab: the repository menu leads to it from every page, and each repository on a workspace's Home has a Setup button that says how many steps are left and opens its Setup panel beside the list |
| Workspace Home | Which of your repositories needs someone? | Repositories, groups, Set up several (saved work or token counts in the repositories you tick, one press, one pull request each), New workspace |
| Workspace Defaults | What does every repository start with? | Agents, Merging; each panel shows who differs. Hidden with one repository (owner, 18 Dec) |
| Workspace Knowledge | What do agents know in every repository? | The same page as a repository's ([`knowledge`](../knowledge/README.md), owner, 27 Dec). It was a part of Defaults. Hidden with one repository |
| Workspace People | Who is here, and what may they do? | One list, Invite, company sign-in |
| Workspace | What is this workspace, and what is connected to it? | Name, accounts, plan, download, delete |
| Cases (operator only) | Who needs help from us? | Cases, workspaces, log |

**Pages that become a panel or a row:** task, pull request, decisions, security, instructions sent, model key, error tool, setup, stop using, projects, New workspace. Old addresses and links in messages lead to the new place.

## Where every setting goes
All 67 settings in `internal/levels` have a place: in a panel, or under "Changed less often". A test compares the two lists (`levels.Defs()` against the list), and another does the same for every page action: each `POST` route under `/r/`, `/w/`, `/account` and `/notifications`.

| Setting | Panel | Changed less often, in the same panel |
|---|---|---|
| Builders | Agents › Builders: each agent, with Pause, Test and Stop this run | What builders are told |
| `review_parallel` | Agents › Reviewers | |
| `planner` | Agents › Planner | `ideas`, `tasks.planner_tasks`, `planner_skip_limit` |
| `security`, `qa` + `qa_url`, docs tasks and release notes, `triage`, `improver` | Agents, one row each | |
| `recovery.helper`, `suggestions.apply` | Agents › AI helper | `recovery.checks_a_month`, `suggestions.ranges`, the helper's five uses |
| `agents` | Agents › Agents at once | `start_budget`, `starts_paused`, `aim_hours`, `max_open_tasks`, `max_waiting` |
| `max_open_per_folder` | Agents › Open changes per folder: a row, because the owner has changed it by hand | |
| `quiet_hours` | Agents › Hours | |
| `usage_budgets` | Agents › Budget | `plan_limit`, `use_leftover` |
| `claim_minutes`, `run_minutes`, `review_rounds` | Agents › Limits for one task | `run_usage`, `run_reviews`, `run_tasks`, `biggest_task` |
| `agent_rules`, principles, packs, `pr_checklist` | Knowledge › House rules: one list, told or checked | |
| `references`, skills | Knowledge › Documents and skills | `must_read.not_received`, `skills_only` |
| `prompts.about_code`, `repo_files` | Knowledge › Your code, with the text agents get | |
| `label` | Work › GitHub issues | |
| `app_errors.act` | Work › Errors from your app | `app_errors.helper_sees`, `app_errors.tasks_in` |
| Order | Work › Order | `routing.one_at_a_time`, `routing.folders_first` |
| `merge` | Merging › How careful, Folders with their own rule | |
| `mode` | Merging › Who merges | |
| `risky_files` | Merging › Risky files | `risky_found_off` |
| Approvals | Merging › Whose approval counts | `reviewers`, `merge.approval_carries_over` |
| `merge.max_per_hour` | Merging › Speed | `merge.train`, `merge.train_size`, `merge.trains_at_once`, `merge.fresh_base` |
| `merge.stop_after_break`, `merge.auto_revert` | Merging › A merge breaks main | |
| `ci.rerun_failed_on_main`, the re-run on pull requests, a task for each random failure | Merging › Tests fail at random | |
| `recovery.mode` | Merging › Work gets stuck | `recovery.after_minutes`, `recovery.actions_a_day` |
| `agent_detection`, `branch_name`, `branch_types`, `ci.trusted_statuses` | Merging › For engineers, which also lists every rare value and opens the settings file | |

Recent changes have one home, the repository's Setup page › What changed here, with Undo. The status issue on GitHub is under What reaches you. "Needs no tests" shows on Merging only on a server that allows it. Only whoever runs the server sets public live pages, plans, limits for each workspace, code hosts and how long data is kept.

## Built, but no one can turn it on in the app today
| Feature | Today |
|---|---|
| Security reviewer, triage agent | API or settings file only. The triage guide points at a choice Team doesn't have |
| QA tester | Its switch starts nothing: the form that says what an agent may start offers only builders, reviewers, planner and improver |
| The helper's five uses, re-runs on pull requests, tasks for random failures, opening an agent's pull request | Settings file only |

**The fix:** Turn on also gives the job to an agent that is connected ("Who runs it"), in one save. The issue sorter reads strangers' text, so it needs an agent of its own that can only read; its panel opens Add an agent with that role picked.

## Easier than today
- **Linear, Jira, GitLab, ClickUp:** sign in, then pick from a list, once for the workspace. New work: until a service has its sign-in, its form stays.
- **A checked house rule** is in your words; Mergepace offers the matching ready-made check.
- **First agent:** where it runs, then what to paste. My computer is picked first, because it takes one line. The cloud needs three things pasted, and the page says so.
- **People:** a role says what the person may do. **Viewer** sees names, numbers, settings and task titles, never code · **Member** also groups repositories · **Admin** also makes rules stricter and invites people · **Owner** also gives every role and renames the workspace. Under them: "Taking work, pausing agents, merging and loosening a rule always need access on GitHub."
- **New workspace** never picks an account in advance.

## One list of features
It grows from the settings list in `internal/levels`, in a package of its own outside `internal/web`: name, line, page and section, words to find it by, cost, needs, which count shows its result. It makes the rows, Find, Defaults and the docs table. A test fails when a setting or page action isn't in it, has no line, or shows on two pages, and on a fold named More, Customize or Advanced.

**What a feature did:** counts from saved events, last 7 days ("4 written this week"). Runs are saved as builder or reviewer only today, so the planner, improver, QA tester and docs writer need a count each first. No count, no number.

**Find when nothing matches:** the AI helper may name one row, from the list only. Find counts words that found nothing, without who typed them.

## What the preview was tested on
Every page, row and choice, as admin, member and operator, with rules in a file and with the code host not answering, in light and dark, at 1280 and 390 px. Find: 25 of 30 phrases it had never seen were in the first 3. Not tested: real users, screen readers, longer languages.

## Rules for the move
- Moving a setting changes no value. (Four defaults changed later, on purpose: [defaults](../defaults/README.md), owner, 2027-01-01.) "Looser:" still asks first, and so does turning on an agent where it does today.
- House rules and principles merge on screen only: both keep their saved form, limits and history.
- One notice, once: "Rules is now Merging and Knowledge". Find knows the old names.
- Replaces parts of docs/design/app (tabs, Team, Rules) and docs/design/workspace (tabs).

## To check while building
- The preview's choices against the code: the code's allowed values and defaults win.
- Merges an hour, and planner and improver starts, are one saved value on both pages today. If not, the stricter one wins.
- A task's panel is as fast as its page is today.
- The Report's "waiting in line" mixes waiting for an agent with waiting to merge (`timeStepLabels`). Show the two apart.

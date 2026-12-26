# Weak spots: Mergepace finds its own problems and gets them fixed (design, 2026-12-26)

Owner request (owner, 2026-12-26): Mergepace gets better as people add repositories. It finds the problems people meet, and the problems in its own engine, rules and agent runs, logs them without saying whose they are, and gets them fixed. Decided the same day: the same problem in 3 or more workspaces opens a task by itself; every workspace on a shared server is counted, with an off switch; a self-hosted server sends nothing to anyone.

> This design amends the operator design ("What becomes a case": the same cause in 3 or more workspaces) and AGENTS.md ("Facts decide; a model only explains and suggests"). Where they disagree with this file, this file wins for weak spots. The words on screen follow `docs/design/messages/README.md`.

## Problem

A crash becomes an issue by itself. Most problems don't crash: a feature is on and never does anything, a setting saves and changes nothing, two pages give different answers, a team waits for a merge that should have happened. Each is visible in saved facts, but only for one repository at a time, so a person has to notice it.

**It works when** most problems become a task before a user or the operator notices, and each fix is checked against the numbers that opened it. **It fails if** it floods the task list, a workspace can be recognised in a public issue, or it blames Mergepace for a team's own slow tests.

## What it looks for

Fixed rules decide, never a model. A **spot** is a kind and a **what**: a fixed word from Mergepace's own source, such as a setup step, a route pattern, a hold's code or a setting's name.

Every count has an **out of**: how often it could have happened. Without it nobody can tell a fix from a quiet week.

### People

| Kind | Counted when | Out of |
| --- | --- | --- |
| `setup_stopped` | A repository reached a setup step and not the next one for 3 days, once for each step | Repositories that reached the step |
| `press_failed` | A form was refused (400, 409 or 422), or one person sent the same one 3 times within a minute | Times it was sent |
| `slow_page` | A page took over 2 seconds | Times it was opened |

Answers that say who may do something (401, 403, 404, 429) aren't counted: they do their job.

### Engine

| Kind | Counted when | Out of |
| --- | --- | --- |
| `promise_broken` | One of the no-stall checks (`internal/watchdog`) had to free something | Agent starts |
| `stepped_in` | A person merges what Mergepace could have merged, resumes merging, starts a builder by hand, or undoes a merge | Merges |
| `never_acts` | A feature is on, had work for it on 7 days or more, and did nothing for 14 days | Repositories with work for it |
| `disagree` | The same fact about one day, kept in two places, differs once the day is over | Days compared |

`disagree` compares what is saved for a whole day (merges, agent starts, merge trains) in the history and in the Report's own rows. Two pages open at the same moment can differ for a second and be right, so pages aren't compared.

### Rules and settings

| Kind | Counted when | Out of |
| --- | --- | --- |
| `wrong_default` | Half or more of the workspaces that set a setting moved it the same way from the server's value, and at least 3 did | Workspaces that set it |
| `needless_hold` | Merging was stopped after a bad merge, a person resumed it, and main stayed green for 7 days | Stops |
| `no_effect` | The value saved for a setting isn't the one the engine's settings hold, looked at once a day | Settings compared |

### Agents

| Kind | Counted when | Out of |
| --- | --- | --- |
| `wasted_run` | A start found no task (by reason) or never called in | Agent starts |
| `done_twice` | Two agents' pull requests for one task, open at the same time | Agents' pull requests |
| `back_and_forth` | Changes asked 3 times or more on one pull request | Agents' pull requests |

### After a deploy

`worse_release`: on a day the server got a new version, a count above is at least 3 times higher than on the same weekday a week before, also as a share of its chances, with at least 10 cases, in repositories that were there on both days. Looked at once the day is over. The task names the versions of that day. It never says which change did it.

### What is never a weak spot

A team's own slow or flaky tests, a pause it chose, a limit it set, quiet hours, a budget that is used up, and a wait for one of its own people. Each kind lists the codes it leaves out, and a code it doesn't know is left out too.

## Types of repository

When a repository is added, and once a week after, Mergepace saves its rough type: size (up to 500 files, up to 5,000, more), main language, code host, whether it runs tests, and whether it has a merge queue. A weak spot can then say "in repositories with no tests". The type is worked out from facts already read: no new read of the code host.

## From a count to a fix

1. **Count.** One saved number for each repository, day, kind, what and version. Counts that come from saved events are added up once a day, in the database. The two that aren't events (`press_failed`, `slow_page`) are added up in memory and saved every 5 minutes while there is something to save. Never a row for each thing that happened.
2. **Decide**, once a day, on whole UTC days:

   | Seen in the last 7 days | What happens |
   | --- | --- |
   | In 3 or more workspaces that are at least 7 days old | A task in the server's own repository, for agents |
   | In a workspace the operator lists as their own | The same, from the first one, once it happened 3 times |
   | In any other | It stays on the operator's page. **Make it a Mergepace task** is there, as for a report |

   A workspace that is newer doesn't count towards the 3, so nobody can open tasks here by making three workspaces and pressing a button.
3. **The task** says the kind, the what, in which types of repository, "3 or more workspaces" or "our own workspaces", the version, and how to tell it is fixed. An exact number of workspaces is written only from 10 on. A type of repository is named only when 3 or more of the workspaces share it.
4. **Reproduce first.** For the engine, rules and agents, "Done when" asks for a case in the simulator (`internal/sim`) or a test that fails before the fix. An agent that can't make one gives the task back with what it tried.
5. **Merge** under the repository's normal rules.
6. **Check.** 14 whole days after a newer version started (at least 30 minutes after the task was closed; none within 7 days: it says so), against the 14 days before the task, as a share of the times it could have happened:
   - lower by half or more: "Fixed", and the task says by how much, in percent, never the counts;
   - otherwise the task opens again, once; the second time it goes to the operator;
   - fewer than 30 chances on either side: "Too little use to tell".

**Limits:** at most 3 new tasks a day and 10 open at once, the ones that cost the most first (workspaces times time lost). The rest wait on the page.

### What waits for the operator

A fix that makes a rule looser or changes a default, a limit, a permission or who may approve. `wrong_default` and `needless_hold` always do: they open as a proposal with its numbers, without the task label.

### Before any task opens

The rules run over the last 30 days of the operator's own workspaces first, and the page shows what they would have opened. Tasks are turned on by the operator, in the server's file, after comparing that list with the bugs people filed by hand: at least 5 of them found, and at most 1 in 4 of the list wrong.

## Problems no rule expects

Once a week the improver agent of the server's own repository gets the list (kinds, whats, numbers; never a workspace or a repository), and may propose at most 3 new things to look for. A person accepts or skips each, as for any proposal.

## What people see

- **Operator › Weak spots:** *Needs you* · *Being fixed* · *Fixed*. Each row: what it is, how many workspaces, time lost, the trend over 4 weeks, its task, and the result.
- **Settings › Workspace, "Help improve Mergepace":** on, with what is counted. An admin can turn it off; that deletes the workspace's counts at once. Shown only where the server counts every workspace.

## Settings (the server's file only)

| Setting | Default | What it does |
| --- | --- | --- |
| `weak_spots.own` | empty | The operator's own workspaces, counted from the first one |
| `weak_spots.everyone` | off | Count every workspace that didn't turn it off |
| `weak_spots.tasks` | off | Open tasks in `MERGEPACE_PROBLEMS_REPO`. Off: the page only |

With all three at their default, nothing is counted.

## Privacy

- **In the database a count belongs to a repository**, so that 3 different workspaces can be told apart and a workspace's part can be deleted. It isn't anonymous there, so no page or text may call it anonymous. A task holds nothing that leads to a workspace.
- Never kept: who did it, names of files, branches or people, titles, code, comments, what was typed, an address.
- Counts and types of repository: 90 days, and deleted with the workspace's data. A task's own numbers hold no workspace and stay.
- A task's text is made only from fixed words, checked like the server's own errors (`internal/problems`).
- `weak_spots.everyone` stays off on a shared server until its privacy page says all this.
- Nothing leaves a self-hosted server, unless whoever runs it names a repository of theirs for tasks.
- What is found is used to fix Mergepace. It never changes another workspace's settings: each organization still learns only from itself (`docs/design/learning/README.md`).

## Where the code goes

- `internal/weakspot`: kinds, thresholds, the decision, the task's words and the verdict. No `Server`, store, page or clock.
- `internal/store`: the counts and the spots.
- `internal/web/operator`: the page. `internal/web` gets the route, and nothing else grows.
- Reused: `events`, `watchdog`, `faults`, `problems`, the issue writer in `apperrors`, `deploy`, `repoprompt` (languages), the job system.

## Ways considered

| Way | Good | Bad |
| --- | --- | --- |
| **Count facts Mergepace already has, plus a few new ones (picked)** | Cheap, private, can be checked | Finds only what a rule looks for; the weekly step helps |
| Record clicks or screens with an outside tool | Shows everything | People's work leaves the server, and someone has to watch it |
| A model reads logs and activity | May find the unexpected | Costs grow with use, can't be checked, breaks "Facts decide" |

## Build order

Each step is useful alone. Steps 1 to 6 need only the operator's own workspaces.

1. The kinds, thresholds, decision and verdict, tested with made-up histories, some with nothing wrong.
2. The daily counts from saved events: `promise_broken`, `stepped_in`, `wasted_run`.
3. Operator › Weak spots, with what the last 30 days would have opened.
4. Tasks from them.
5. The check after the deploy.
6. `never_acts`, `no_effect`, then `disagree`.
7. `setup_stopped`, `press_failed`, `slow_page`, and types of repository.
8. The off switch and `weak_spots.everyone`.
9. `wrong_default`, `needless_hold`, `done_twice`, `back_and_forth`.
10. `worse_release`.
11. The improver's weekly look.

## Not known yet

- Whether 3 workspaces in 7 days is right. The first month shows it.
- Which `stepped_in` cases are saved well enough to count. Step 2 finds out and says what it leaves out.

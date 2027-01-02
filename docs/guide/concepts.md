# Concepts

The words Mergepace uses, a few lines each. Every detail is in
[Concepts in detail](reference/concepts-in-detail.md).

## Tasks

A task is work an agent can do: an issue with the `agent-ready` label, and
optionally a `Paths:` line naming the files it may change (leave it out and
Mergepace works them out when it can). You see them on the **Work**
tab, a board from **Up next** to **Merged today**: each card says why the
task waits or who works on it.

**Today** opens with how many things need you, or **Nothing needs you**, and
one sentence about the rest, with **Pause** and **Go away**
under it. When the page shows what Mergepace saved, it says how old it is
("Updated 3 minutes ago"). Beside it are the first three things that need
you: security first, then what holds up the most tasks and pull requests, then
the oldest, with what can wait last under **When you have time**. A pull request
has one line. The first is open, with its button and a **Why** where there is
one; press **Show** to open another. The rest are folded under "N more need you",
what Mergepace is already dealing with folds under "Mergepace is on it" and
isn't counted, and suggestions that can wait fold under "N suggestions, no
rush".

Below is the line to **main**: one row for each change on its way, with its
title and who works on it. A mark on the row says where it is (**Building**,
**Tests**, **Review** or **Merging**) and what it is doing. Green moves by
itself, amber waits for something, such as a review or a fix, and red with a
square needs you. At most six rows show, and **See all work** opens the
rest. At the end of the line, **Main** says whether its tests pass, how many
changes merged today, and the newest three with their titles. Under the rows, a small square
stands for each task that hasn't started, grouped by what it waits for, such
as another task or a busy folder. The line changes by itself as things
happen, and a screen reader hears a short summary at most once a minute. The
lists behind it (working now, up next, pull requests) are folded under it.

When tasks wait, nothing can start an agent by itself and none has asked for
work for a day, Today, **Work** and **Setup** say since which day, with
**Connect an agent**.

Pull requests with merge conflicts are among the things that need you, and
so are open security alerts, for people with write access. The **need you**
button in the top bar and **Home** count the same things. **Last
7 days** has six numbers, such as how many of the agents' pull requests
merged a day and how often main was working, and the merges of each day, with
a link to the **Full report**.
Rows have a
title and one short line; files and agent names are folded under
**Details**. A card or a **Why** link opens the task's own page: where it is
on its way to main, the one thing it needs, and **What happened** in plain
words. Times such as "33 minutes ago" keep counting while the page is
open.

### Focus order

Agents take, in order: the fix for main when its tests fail, urgent tasks,
tasks with your focus labels, then everything else, oldest first. Pick focus labels on
**Work › Order**.

### Waiting for another task

A task whose text has a line like `After: #129` isn't handed out until #129
is done. A pull request can wait the same way: put `After: #129` on a line
of its own in its description. While #129 is open, no builder or reviewer is
started for that pull request, and **Needs you** lists it as waiting for
#129 to merge, with nothing for you to do. Once #129 has merged or closed,
starts resume on the next run, with no one needing to remove a label; if
main moved meanwhile, the conflict is fixed first. Only pull requests the
agents you named opened count; a line on anyone else's pull request is
ignored.

## Who holds which files

An agent that takes a task holds its files, so no other agent edits them.
The hold renews while the agent works. If the agent goes quiet (2 hours by
default), the task is free again and **What happened** on Today says so.

## Pace: why an agent waits

Mergepace adds agents while pull requests merge on time and slows down when
they pile up. A waiting agent is often right. **Agents are on hold** means a
limit is reached; **Waiting for work** means nothing is free to take.

### How many agents at once, when, and how much

On **Agents**, under **How much**, each row opens its setting: **Agents at
once**, **Hours** and **Budget**.

- **Agents at once**: pick a size, or set the number yourself. More agents
  finish more work until they wait on each other's folders.
- **Hours**: agents start new tasks only in the hours you allow, on your own
  clock.
- **Budget**: how much agents may use. Change it, or remove it.

For **Agents at once**, pick a size:

| Size | Agents at once | Reviewers at once | Agent starts a day |
|---|---|---|---|
| **Low** (new repositories) | 2 | 1 | 10 |
| **Normal** | 8 | 2 | 24 |
| **High** | 20 | 3 | 200 |

Lowering saves at once, with **Undo**. Raising lists what gets looser
first. Both are said under the row you changed.

The rest is in the other rows under **How much** on the **Agents** page, with
rare values under **Changed less often**.

### Groups

A group puts some of a workspace's repositories together, so you see them
together. It holds no settings: those are on the workspace and on each
repository. Make one on the workspace's **Home**, in **Group repositories**. See
[Workspaces and groups](workspaces-and-projects.md).

### Who works here

On **Agents › Connections › A ready-made team**, pick **Just me** (builders), **Small team**
(plus reviewers and a planner that answers questions) or **Full team**
(plus a planner that writes tasks and an improver). It sets roles only,
never who may merge.

## Task sizes: light, standard, strong

A task needs a **light**, **standard** or **strong** agent, by its size and
risk. An agent takes tasks at its own size or below.

A kind of work (Database, Design and so on) can ask for at least a strong
agent for the tasks on its files or with its label. It only ever raises a
task's size, never lowers it. A kind can also name a connection to try
first, such as the one that can open a browser for page work. When that
connection is free, the new agent starts there, and the start says why.
When it isn't free, or it is paused or gone, any other connection starts
the agent at once, so nothing waits for it. Either way the start counts
in the same limits and budgets as any other.

## Merge rules and reviewer agents

Merge rules decide who may merge each pull request. **Merging › How careful** asks one question, how careful Mergepace should be:

- **Careful** (the default): a reviewer agent reads every change, except
  docs.
- **Balanced**: big or risky changes get a reviewer; small ones merge once
  tests pass.
- **Fast**: green tests are enough, except for risky files.

**Only people approve**, stricter than Careful, is the fourth choice there.

Nothing merges while tests fail or haven't run. A **reviewer agent** reviews
and approves, so a rule that asks for a review doesn't need a person.
More: [How to set merge rules for a solo owner](how-to/set-merge-rules-solo.md).

## When each agent runs

The **Agents** page starts with **Now**: who is working on what (the same agents Today counts), or "Nobody is working" with who was last here, and the **Add an agent** button. Jobs that are off are folded under "N more jobs you can turn on". While no agent is connected, the one button to connect one stays on top and the settings are folded below it.

On **Agents › Who does what**, every row starts with when that agent runs, whether it is on or off, and its panel says it again. An agent with a choice shows the choice in force once it is on ("After a risky merge") and what it can be while it is off ("Weekly, or after a risky merge").

| Agent | When it runs |
| --- | --- |
| Builders | When a task is free |
| Reviewers | Before a merge |
| Planner | After a merge |
| Security check after merging | Once a week, or after a risky merge |
| QA tester | After a deploy, or once a day |
| Docs writer | After a merge |
| Issue sorter | When an outsider opens an issue |
| Improver | Once a day, or every 6 hours |
| AI helper | When something is stuck |

Only reviewers look at a pull request before it merges. The other agents can't hold a merge. Their panels say so, and where to go instead: for a look before a merge, the Reviewers panel; for docs that must change with the code, the rule check for docs on Knowledge.

## Kinds of work

A kind of work names some files, such as database changes, and says something to each side:

- **Builders are told** what to mind before they start a task on those files.
- **A reviewer of its own** reads the change for that one thing, beside the general reviewer.

The ready-made ones are security, database, design, tests, API compatibility, dependencies and speed. Two more are for builders only, called by a task's label: bug fix and clean-up. All are off until an admin turns one on.

Open **Agents › Builders** or **Agents › Reviewers**: both list the same **Kinds of work**. Press **Add one** and pick one. Then say which pull requests call it:

- **Ask one of your agents which files.** This uses one run of your agents. It reads your repository, whatever its language, and proposes the files. Its list shows up under **Needs you**, each pattern with how many files it matches; patterns that match nothing are left out. Nothing reads them until you press **Accept**, which turns the kind on with them.
- **Every pull request**, or **Pull requests with a label** your team gives.

Mergepace finds security's files itself: the ones your rules already treat as risky. Press **Turn on**: that turns both sides on. A row then says what it does, like "Database: 12 files · builders told · review needed".

Kinds that are on keep their files. An agent may later propose new files for one; you accept or skip that too, and anything that takes files away is listed first.

Press a kind that is on to change it:

- **Which pull requests:** those that change its files, or every one if you pick that.
- **Builders:** told, or not told, and the words they get. No task ever waits for this.
- **Reviewers:** **Review needed** makes its approval count on top of your merge rules, so turning one on only makes merging stricter. **Advice only** writes what it finds and holds nothing. **No review** leaves the change to the general reviewer.
- **Which builder** and **Which reviewer:** any agent, or a strong one.
- **These agents first:** one of your connections that gets this work while it has a free place. While it is busy, any other agent takes the task. You see this once two connections start builders.

**Turn off** removes the kind. Anything that makes a review looser is listed first, and you say yes to it. Each pull request a kind's reviewer reads is one more run, from your own agent plan.

This isn't the **Security check after merging**, which looks at what has already merged and can't hold a merge.

## How agents start

Under **Agents › Add an agent** you pick your agent by its name, and where it
runs when it can run in several places, such as **A routine on claude.ai**, **A
computer or server** or **Your CI**. Mergepace starts it when there's work. An
agent in **A chat app**, or one that signs in to Mergepace itself (Codex,
Grok Build), asks for work when you tell it to. On a computer or server, a small
program waits for a task, runs the agent and hands the task back.

## Only agents you know

Want to approve each new agent yourself? Open **Agents › Builders**, then
**Changed less often**, and turn on **Only agents you know**. A new agent then
gets no task until an admin accepts it under **Needs you**. The same place lists
every agent seen here.

Turning it on is one press. Turning it off asks first: it lists what gets
looser (a new agent gets work without being accepted, and how many agents
waiting to be accepted get work at once, with up to three names). **Let them
work** turns it off; **Keep it on** changes nothing. If something changed since you
opened the page, for example another agent started to wait, it asks again
with the list as it is now.

## Agent statuses

On **Agents › Builders**, each agent shows one status: **Paused**, **Key cancelled**,
**No news** (it has a task but hasn't called for a while), **Idle** (it hasn't
asked for work lately), **Working** or **Waiting for work**.

## When tests fail on main

When tests fail on main, merges wait until it is fixed. The next free agent
gets the task to fix it, and the other agents keep working. Today names the
run that failed.

Next: [How to write a good task](how-to/write-a-good-task.md), or
[Troubleshooting](troubleshooting.md).

# Concepts in detail

Every detail behind the words Mergepace uses. For the short version, read [Concepts](../concepts.md).


## Tasks

A task is a piece of work an agent can do: today, an issue with the task
label (`agent-ready`). Each task names the files it may touch in a
`Paths:` line. You see them on the **Work** tab, a board from **Up next** to **Merged today**.

Mergepace's own list takes tasks too: add one with `mergepace task add` or the API ([tasks](../../tasks.md#mergepaces-list)). Other sources (a webhook) are planned. See
[docs/design/tasks](../../design/tasks/README.md).

### Focus order

To change what agents take next without editing a list by hand, pick up to 10 of the repository's labels on the Rules tab, under Customize › More › "How work is handed out" (admins only). Agents then get tasks in this order:

1. The fix for a red main, and other tasks Mergepace made itself.
2. Urgent tasks.
3. Tasks with your first focus label, then the second, and so on.
4. Tasks you chose to hand out first, in the order you listed them ([tasks](../../tasks.md#tasks-handed-out-first)).
5. Everything else, by priority and then oldest first.

In `.mergepace.yml` it is `tasks.focus`, a list of labels. Leave it empty for no focus. A repository's own choice on the Rules page replaces the server's list. To turn off a focus the server sets, pick "No focus, not even the server's" in the first picker and save. The page reads the repository's labels at most once a minute, so a label you just made may take a minute to show.

## Claims and files

When an agent takes a task, it **claims** the task and its files. No
other agent gets a task whose files are claimed, so two agents don't
edit the same file. A claim lasts a while and renews as the agent works.
If an agent goes quiet, its claim ends and the task is free again.
**What happened** on Today then says so, for example "#15 was
given back at 17:10 (no news from laptop-1)". An agent is quiet when it
hasn't called Mergepace for 2 hours (change it with **Take a task back
after** under **Rules › Customize › More**).

An open pull request holds its files too. When tasks wait only for those
files, its card on Today says so ("Blocks 5 tasks"): merging it frees them.
The planner is told which files open pull requests hold, so it writes new
tasks away from them.

**What happened** reads in plain sentences. It names an agent by its role
("Builder took #307", "Reviewer asked to merge #2753: not yet", "The
reviewer launcher works again"). A line about a pull request links to
it. The account, the run's ID, the branch and the launcher's address
show when you hover over a line. One run's events a few minutes apart are
one line ("Builder took #307; Builder opened pull request #2754; Builder
gave back #307"), and the Report's list reads the same way.

Every saved change to the rules and limits adds a line to **What
happened** too, naming who changed what and the value before and after:
"octo-owner changed Agent starts a day: 200 → 1,000", "octo-owner changed
who may merge: Careful → Balanced". One save is
one line, whether it was made on Rules, Customize, Team › How much may agents use? or
through the settings API. A save that changes nothing adds no line, and
a change of what Mergepace does keeps its own line. A change Mergepace
makes on its own reads "Mergepace changed …", and one made with the
server's own access key reads "Someone using the server's own access key
…", since no person is known. Changes made for a whole workspace
are in its history, not in a repository's **What
happened**.

You see every agent at work, with or without a claim, under **Working now**
on Today, with the files they hold in **Details**.

Today never makes you wait. It shows the last cards Mergepace read at once,
and brings them up to date in the background. When they are a few minutes
old, a line says "Updated 30 minutes ago · updating" until the new ones
arrive. When something happens in a repository you have looked at before
(a claim, a merge, a webhook), Mergepace brings its cards up to date right
away, even with nobody on the page, so your next visit shows current cards.
The first time you open a repository, a loading row shows for a few
seconds. Buttons on Today (such as accepting an agent) still check fresh when
you press them.

## Pace: why an agent waits

Mergepace starts and keeps agents at a pace. It adds agents while pull
requests merge within the target and slows down when they pile up. So an
agent that waits is often doing the right thing: the repository has
enough work in flight.

Today says why. **Agents are on hold** means a limit is reached;
**Waiting for work** means there's nothing free to take.

Builders, fixers and reviewers all count against Most agents at once; the
fixer for a broken main, the planner and the improver don't.

### How many agents at once

The **Team** tab's **How many agents at once?** card starts with the sizes, then
shows Most agents at once as one number with − and + (it saves at once; lowering it lowers Fewest with
it), a picture of the lanes in use, and a line on what to expect: past three
at once, more agents start waiting on each other's folders. **When do they
work?** draws the hours agents may start new tasks (outside the quiet hours,
on your own clock) as a bar per group of days, with **Change hours** under it,
and **How much may agents use?** draws the usage budget used so far; the
budget form is under it. **More limits** is a card of its own after them, in four
groups that say their numbers while they are closed.

A size sets several numbers at once, so a small plan doesn't run out halfway.
Pick one:

| Size | Most agents at once | Agent starts a day | Reviewers at once |
|---|---|---|---|
| **Low** (for a small plan, or one key with a spending limit) | 2 | 10 | 1 |
| **Normal** | 8 | 24 | 2 |
| **High** (for a large plan) | 20 | 200 | 3 |

The sizes are cards: pick one and it shows what changes first, then saves. Each
says what it sets in one line, for example "2 at once · 1 reviewer · 10 agent
starts a day", and the one in force is ticked. A
repository you add starts on **Low**. Repositories added before that keep the
numbers they have. Choosing a size changes only those numbers. A new
repository also starts with "An approval counts after main is merged in" on
(see [Merge rules](../../merge-rules.md)); repositories added before keep it
off unless they turned it on.

The fold **Fewest agents, reviewers and agent starts a day** has one row for each
other number: **Fewest agents at once**, **Reviewers at once** and **Agent starts
a day**. It is open when one of them is your own. Their − and + go
from 1 to 50 for most and fewest agents (fewest never past most), 1 to 5 for
reviewers and 1 to 1,000 for agent starts a day; a number already set above
that stays in reach, and server admins get the full ranges.
Each has − and + and a box to type in (what you type saves when you leave the box or press Enter),
shows the range it accepts and its default. A small label shows only where it
matters: **Changed here** when this repository set the number, **Set by the
workspace** when only workspace admins can change it, and **Fixed on this
server** when only whoever runs Mergepace can. More limits and the usage budget
use the same labels. Above the cards, one line names every workspace default
this repository changes, each a link to its control.

**Open pull requests limit new work.** Apart from how many agents work at once,
Mergepace hands out no new task while the agent pull requests open (reviewed
or not) are at or over what can land in 2 hours: the merges an hour (from the
last 7 days, or the merge limit when the code host needs branches up to date)
times 2, and at least 2. Until it has seen 20 merges in 7 days, the limit is 3
times **Most agents at once**. "Fewest agents at once" never pushes past it.
Fixes for open pull requests, reviews and merges go on. Today and
`repo_status` say "Landing is the limit: 30 pull requests open, about 4 can
merge in 2 hours. New work waits until fewer are open." There is nothing to
set: merge or close pull requests and new work starts again.

The workspace can hold a number. Its label then reads **Set by the workspace**,
with "Only workspace admins can change this." The number shows as text, with no
− or +, and a size or a number that would change it is refused; nothing is
saved. The other numbers stay yours to change.

Two buttons take back a number you set here:

- On a row that says **Changed here**, **Use the workspace value** removes this
  repository's own number, so the workspace's applies. If that makes things looser, it lists the
  "Looser: …" lines first and saves only when you press **Use it**.
- If you had set a number here and the workspace then took it over, the row says
  "This repository's own value (…) is kept but doesn't apply while … locks
  this. It applies again if they unlock." **Use the locked value and forget
  mine** removes it. It never makes anything looser, so it asks nothing.

A repository whose numbers match no size has **Custom** ticked.

Making a limit lower saves at once and says, for example, "Saved: Most agents
at once 10 → 8", with **Undo**. Fewest can never be above Most: lowering Most
lowers Fewest with it, and the line says so. Making a limit higher, or going
to a bigger size, lists every line that gets looser ("Looser: …") and saves
only when you press **Use it**; **Keep** leaves things as they are. Undo
asks the same way when it would loosen. Changing any of this needs admin
access to the repository; others see the numbers.

### Projects

A **project** groups some of a workspace's repositories, so you see them
together and their numbers add up. It holds no settings. A repository is in one project at most.
Open the workspace's page (`/w/<workspace>`) and its **Projects** tab:
each project is listed with its repositories, and the repositories that are in
no project are under **Other repositories**. Everyone who can see a repository
sees it in the list; the workspace's Members, Admins and Owners get the buttons.

- **Make a project** asks for a name and, if you like, which repositories go
  in it: a checklist of the workspace's repositories, each with where it is
  now ("not in a project", "now in Client X"). With none ticked it makes the
  project at once. With some ticked it first shows one preview of them all, by
  repository, with the lines that get looser ("Looser: …") first; **Make it**
  makes the project and moves them in one step. The
  repositories keep the rules they had: a project sets none.
- **Add repositories** on a project is the same checklist (without the
  repositories already in it), with one preview and **Move here**.
- **Rename** changes the name.
- Each repository has a **Move to** choice and a **Move** button. Choosing
  alone changes nothing: **Move** first shows what the move changes, with the
  lines that get looser ("Looser: …") first, then the other changes and the
  values the repository keeps. Nothing changes until you press **Move it**;
  **Cancel** leaves things as they are.
- **Delete** shows the same kind of preview ("Deleting project X moves its
  repositories to "Other repositories""). **Delete it** deletes the project. It is
  kept for 30 days: under **Deleted in the last 30 days**, **Undo the delete**
  shows what comes back and asks first, too.

If something changed between the preview and your press (another admin changed
a setting, or moved the repository), nothing is made: the page says "Something
changed since this preview. Here is the new one." and shows the new preview.

### Who works here

One question under **Team › Advanced › Who works here** sets which agents work in a
repository. It lists four choices, marks the one that fits what is connected
"recommended", and shows "Now: …" on the one in force:

| Choice | Roles started | Planner | Improver |
|---|---|---|---|
| **Just me** | builders | off | off |
| **Small team** | builders, reviewers, planner | asks questions | off |
| **Full team** | builders, reviewers, planner, improver | writes tasks | every 6 hours |
| **Custom** | your own mix | as you set it | as you set it |

A choice sets roles only: it changes the planner, the improver and the roles
a routine that serves several roles starts. Who may merge, and who approves
agents' pull requests, stays on **Rules**: agents open pull requests under
your account, so GitHub doesn't let you approve them yourself, and Rules
says who does instead.

**Who works here** is also a row of cards. Picking a choice that removes work
saves at once and says "Saved: X → Y", with **Undo**. Picking one that adds work (more roles, a planner that writes
tasks, an improver) lists what gets looser first, and saves only after you
confirm. Only admins of the repository can save one. **Custom** is shown
when the planner and improver match none of the other choices; it keeps your
values, and picking another choice replaces them. If the planner or improver
setting can't be read, it counts as off.

## Tiers: light, standard, strong

Each task needs an agent of a tier: **light** for small, safe changes,
**standard** for normal work, **strong** for the hard ones. A task gets
its tier from its size and risk. An agent takes only tasks at its tier or
below. If a task says it "needs a strong agent", that is why no lighter
agent takes it.

## Merge rules and reviewer agents

Merge rules decide, for each pull request, who may merge it. On the **Rules**
tab you pick **Careful**, **Balanced** or **Fast** at the top; a looser pick
lists every **Looser:** line under the choice before anything is saved.
Under **Customize**, each part is a fold that says what it is set to while it
is closed. **When agents' pull requests can merge** lists the rules in force and
has **Change who may merge**, with all four answers and what a pick means for
each open pull request, **What Mergepace does** says whether agents take tasks and merge,
take tasks while people merge, or only watch, and **Merge safety** holds the
checks around merging. The answers are:

- **Only people approve:** people with write access approve on the code host;
- **Careful:** a reviewer agent approves; docs changes merge on their own (the
  recommended answer);
- **Balanced:** small changes merge once tests pass, bigger ones get a
  reviewer agent;
- **Fast:** everything merges once tests pass, except risky files.

Under the three answers that let agents merge, a change to files outside its
task's Paths (the files the task's `Paths:` line doesn't name) goes to a
reviewer agent first, even if it would otherwise merge on its own.

Whatever the answer, nobody merges while tests fail or haven't run.

**Reviewer agents** are agents whose job is to review a pull request and
approve it, so a rule that asks for a reviewer doesn't need a person.

The rules page shows the lines in plain words. See
[How to set merge rules for a solo owner](../how-to/set-merge-rules-solo.md)
and [docs/merge-rules.md](../../merge-rules.md).

## Workers and launchers

An agent is started by a **launcher**: the thing that runs it when there
is work. A launcher can be a scheduled task you made on a platform, a
command-line agent on a machine you run, or a webhook. Mergepace starts
a launcher only when its agents are needed. You can pause one agent from
the Team tab (see [How to pause one agent](../how-to/pause-one-agent.md)).
Under **How agents start**, each launcher is a row named by what it
starts, with its status and a **Test** button; **Pause** and **Change**
are under **More** on the row.

A **worker** is a process on your machine that asks Mergepace for a task,
runs the agent command, and gives the task back when done. See
[docs/worker.md](../../worker.md).

## Agents seen and only known agents

Mergepace keeps a list of every agent name that asks it for work in a
repository (or claims or reviews, or asks whether it may merge from a
GitHub account with write access; asking with read access only, or reading
the status, never counts): when it was first and last seen, the GitHub
login behind it, and how it connects (the connector, an access key, or
started by Mergepace). It says "started by Mergepace" only when the name
ends with the ID of a start Mergepace really made, and the call comes from
that run: its own key, the worker it was handed to, or the GitHub account
it runs as. A name copied from the board doesn't count. Every run of one agent
counts once: `builder-a-s-7f3c` is `builder-a`. Open **Agents seen here**
on Today to see the list. It keeps up to 200 names. When a new
name comes past that, the name not accepted that was seen longest ago is
dropped, so the agents you accepted stay accepted. Only when every name
kept is accepted does an accepted one get dropped: if it calls again, an
admin accepts it again. It can take up to a minute after its call to show
in the list again.

For a day after an agent's first call, **Needs you** on
Today lists it under **New agents (first call in the last day)**, with
its name, when it was first seen, how it connects and its login. Check
that you know it. A new agent isn't stuck: it gets work as usual.

To be sure no unknown agent takes work, an admin of the repository turns
on **Only known agents** under **Agents seen here**. Turning it on accepts
every agent already in the list, so nothing working now stops. Once it's
on, agents are only accepted one at a time: switching it on again accepts
no one. From then
on a new name gets no tasks, claims or pull requests to review: it is
told "This agent isn't known here yet. Ask an admin to accept it on the
repository page." It shows under **Needs you** as **Agent not accepted yet**,
with **Accept**, until an admin accepts it (after 50, the rest are
counted, with a link that opens **Agents seen here** for them). It's off by default, and a
reset or a save of the other settings never turns it off.

Who accepted an agent shows in Recent activity (under **Changes and
actions**): "octo accepted agent builder-c". Turning **Only known agents**
on shows one line for the agents it accepted, "octo accepted 2 agents".

## Agent statuses

The **Team** page gives each agent seen one status, most urgent first,
and a line saying how it runs and what it did last:

- **Paused**: paused on this page, by its name or with another agent on
  the same access key. It gets no new tasks. This replaces every other
  status until someone presses **Resume**.
- **Key cancelled** or **Key ended**: the access key its last calls used
  no longer works. Make a new one on the page and give it to the agent.
  Once the agent calls another way (a new key, a CI job), this goes away.
- **Key ends in N days**: make a new key before then.
- **Quiet**: no call for longer than a claim lasts, with the task it gave
  back since, if any.
- **Working**: it holds a task now.
- **Waiting for work**: it called lately and holds nothing. An agent
  that approved says **never takes tasks** when the launcher that starts
  it only starts reviewers (or, when Mergepace doesn't know its launcher,
  when it took no task lately).

On the **Team** tab, **Your agents right now** shows a card for each
agent, and **Each agent: pause, test, change or stop a run** under it lists
them by role (**Builders**, **Reviewers**, **Planner**, **Other**), with the
ways agents start under **How agents start**. Each row says where the agent
runs: a machine, a launcher, a scheduled task or session (agents that came
in through the connector), or its own access key.

Launchers that start agents get a row of their own when something
happened to them:

- **Stopped starting**: Mergepace stopped starting agents with this
  launcher, with when and why (for example an expired token, a turned-off
  task or a receiver that's down). Fix what's wrong where it runs, then
  press **Test** (repository admins): it starts agents again once the
  test run calls Mergepace. Mergepace also tests it on its own, first 30
  minutes after its last start, so a cause that went away needs no one.
- **Started again**: its test run called Mergepace, so it starts agents
  again. Nothing to do; the row shows for a day.

For a run Mergepace started, the line names how it runs, in a few words
from its launcher (for example **Claude Code, cloud**), or **Terminal** for
a worker on your own machine.

Where each row appears:

- **Machine**: the slots of access keys set up together on one machine.
- **Launcher**: the launcher's own row and one row for its runs, named
  after its current run. Older names its runs used are folded into that
  row (**Also ran as …**). A run working now, or a paused name, keeps a
  row of its own.
- **Your scheduled tasks and sessions**: agents that came in through the
  connector without a launcher. They're never listed under a launcher.
- Agents with an access key of their own and no machine stand on their
  own.
- **Older agents (N)**, under **Team › Advanced**: any agent with no activity for over a day, whatever its
  status, unless it's working now. A paused one keeps its **Resume**
  there. Launchers always stay in view.

Above the list, **Runs that did nothing** says how many runs Mergepace
started in the last 7 days called in, took no task and did no review
or merge. It is the same count as on the Report, which the link opens.
It shows once the Report has numbers.

## Main red and fix-main

**Main** is your default branch. When tests fail on main, Mergepace
stops handing out ordinary tasks and offers one **fix-main** task first.
It takes the fix ahead of everything else, and it holds no files.
The top of Today says **Tests are failing on main**; open the run with
**See the failing run ↗** there.

Next: [Troubleshooting](../troubleshooting.md), or start with
[How to write a good task](../how-to/write-a-good-task.md).

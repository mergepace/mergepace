# Getting started

From nothing to your first agent change, merged on your rules. Most of the
time is waiting for tests.

You need a GitHub repository you're an admin of, and one coding agent
(Claude Code is the shortest way). Words like pull request or merge new to
you? Read [New to this?](new-to-this.md) first.

## How it works

1. Your agent opens a pull request: a finished change that it offers you.
2. Your tests run on it.
3. A reviewer agent or a person approves it, when your rules ask. A reviewer
   agent is a second AI agent, which you connect, that reads the change first.
4. Mergepace merges it, which puts it into your code. You can see which rule
   let it in.

Where does that pull request come from? Pick one:

- **Your agents already open them.** You connect no agent. In part 2, press
  **My agents already open pull requests** and pick how careful to be. Then
  give your agents one line:
  [Land any pull request](how-to/land-any-pull-request.md) has it.
- **Mergepace hands out the work.** You label an issue `agent-ready`, and one
  agent takes it. No other agent gets a task that touches the same files. The
  seven parts below follow this way.

Working alone? GitHub doesn't let you approve a pull request opened under your
own account. Connect a reviewer agent, or pick **Balanced** so small changes
merge once tests pass.

**Get started** walks you through it in four screens, with a bar that shows
how far you are: the repository, your first agent, how careful Mergepace
should be, and a tour of the app. Then you're on **Today**. The
repository's **Setup** in Settings has the rest of the checks: each time, press the
filled button. Done steps leave the list. This guide has seven parts. Every detail is in
[Setup in detail](reference/setup-in-detail.md).

With several repositories, **All repositories** lists them 25 at a time,
slowest first and grouped as on the page ("Showing 25 of 312", then
**Next 25** and **Previous 25**). Type part of a name in **Find a
repository** to narrow the list, and pick **Show**: **Needs you** (only the
repositories with something for you), **Slowest** (only those with a time
to merge or a wait this week) or **All** (the default). The address keeps
what you picked, so you can bookmark it or share it. The card at the top
always counts every repository, whatever the list shows. Under the list are
**Add a repository ↗** (when the GitHub App is installed) and **Groups and
their limits**.

## 1. Sign in and pick the repository

Open Mergepace and press **Sign in with GitHub**. The first time makes your
account. Mergepace reads which repositories you can see and changes nothing.

The Sign in page shows **What happens next** beside the buttons (under them on
a phone): the four steps, and which two to skip when your agents already open
pull requests. If the server also offers sign-in with another code host whose
repositories Mergepace can't open yet, a line under its button says so; it
goes away once they can be opened.

**Pick the repository your agents work in.** With none yet, press
**Install on GitHub ↗**, pick the account or organization, then the
repositories; GitHub sends you back and the next screen opens. With several,
pick one and press **Use this repository**. With just one, Mergepace skips
this screen.

Installing on an account makes a workspace named after it, with you as its
owner. If you're already an admin of a workspace your team set up, Mergepace
first asks one question: **Add GitHub organization fabrikam to workspace
Fabrikam, or make a new workspace?** Your workspace is picked; press
**Continue**. Adding it gives its repositories that workspace's rules, and
its people see them. If that lets more through, Mergepace first lists what
gets looser: press **Add it**, or **Make a new workspace instead**. Pick
**Make a new workspace** to keep the new one, named after the account. You
can rename it on its **Workspace** page, under **Name and address**.

## 2. Connect your first agent

The line on the screen needs the `mergepace` program on the computer your
agent runs on: [get it](../releases.md#get-one), then run `mergepace login`
once.
With a chat app or a scheduled routine there is nothing to install: press
**Other ways to connect**.

Copy the one line, `mergepace next --repo owner/name`, and paste it where
your agent starts (Claude Code, Codex or a script): it asks Mergepace for
the next task each time. The screen says **Waiting for your agent to
connect…** and moves on by itself once the agent asks Mergepace for
anything, no reload needed. **Other ways to connect** opens **Agents › Add an agent** (a chat app, a scheduled routine, a computer or server, your
CI; [the steps for a routine](how-to/claude-code.md)). **My agents already
open pull requests** needs no agent here: you pick how careful Mergepace
should be, and it merges what they label
([Land any pull request](how-to/land-any-pull-request.md)).

## 3. How careful should it be?

Pick **Careful** (a reviewer reads every change, except docs; the default),
**Balanced** (big or risky changes get a reviewer) or **Fast** (green tests
are enough, except for risky files), then **Use this**. These are the same
three choices as on **Merging**, where you can change it any time. **Use this** on
the choice already picked goes straight on to the tour. A choice that lets
more through first says what will happen, right under it: press the button
that says it (such as **Let agents merge**) to save it, or **Keep Careful** (or whichever choice is in force) to go on
with nothing changed. Only admins of the repository can pick; everyone else
sees the choice and presses **Next**.

If you're the only person on the repository, nobody else can approve there,
so the question also says that a reviewer agent reads risky files. To have a
person read them, press **Add a reviewer account**.

## 4. The tour

One card for each tab: **Today** (is everything fine, or what needs you),
**Work** (every task from idea to merged), **Agents** (who works here, and
how much they may do), **Knowledge** (what agents should know), **Merging**
(how careful to be before merging) and **Report** (whether it helps). Press
**Go to Today**.

## 5. Check setup

- **Turn tasks on** (on Setup): agents take issues with the `agent-ready`
  label. If the tour says so, press **Create the label** on Setup.
- **Tests**: Mergepace merges nothing until tests run on pull requests. If
  Setup has the step **Run your tests on pull requests**, press **Open a pull
  request with a test run** and merge it on GitHub.
- **Require it**: makes Mergepace's check required before a merge. Leave
  **Also add two sets of rules: Security basics + Tests with code** ticked.

- **Suggestions** (optional, once an agent is connected in part 2):
  press **Read my repository and suggest settings**. One agent reads your
  repository and sends back suggestions under **Needs you**, each with
  **Apply** or **Skip**. Nothing changes until you press **Apply**. It never
  starts by itself, it uses some of your agents' budget and counts as one of
  the day's starts, and only one runs at a time. The button shows only to
  people who can change settings.

A new repository starts on **Low** (2 agents at once, 1 reviewer, 10 starts a
day), so a small plan doesn't run out. Change it any time on **Agents › Agents at once**. It also starts with **An approval counts after main
is merged in** on, so a reviewer agent doesn't read a pull request again when
only main was merged into it; turn it off in **Merging › Whose approval counts**, under **Changed less
often** (**After main is merged in**).

## 6. Write a first task

Press **Write a first task** (on the tour, or on Setup). It opens a new
GitHub issue with the label and a `Paths:` line already filled in. A good task looks like this:

```
Add a link to the privacy page in the footer.

Paths: web/templates/footer.html, web/static/footer.css

Done when: the footer shows "Privacy" and links to /privacy, and the
page tests pass.
```

- **Paths** (optional): the files the agent may change. Leave it out and
  Mergepace works the files out when it can; add it when you know them.
- **After: #N** (optional): the task waits until #N is done.

Only a label added by someone with write access makes an issue a task.
More in [How to write a good task](how-to/write-a-good-task.md).

## 7. Watch it go through

The mode a new repository starts in is set by whoever runs Mergepace (the
server's default): on some servers it is **Watch only** (no agent starts
until you allow it on the last Setup step), on others **Agents take tasks
and merge**. See which one under **Merging › Who merges**.

Then open **Today**. What needs you comes first. Under it, each change on its way to main has one row across four places (**Building**, **Tests**, **Review** and **Merging**), with a mark that says where it is and what it is doing. Open **Working now, up next and pull requests** under it for the lists, where your task is in one of three places:

1. **Up next**: waiting for an agent.
2. **Working now**: an agent has it.
3. **Pull requests on their way**: the pull request is open, with where it
   is (tests running, waiting for a review, ready to merge) and who merges
   it.

Once it merges, the task is closed and **This week** counts it. The **Work**
tab shows the whole trail as a board: **Up next**, **Working**, **Tests
and review**, **Merging** and **Merged today**.

Nothing moving? Read the **Next:** or **Waiting:** line under **Working
now**: it says why and what to do. Still stuck: [Troubleshooting](troubleshooting.md).

Next: [Concepts](concepts.md), the words Mergepace uses in one page.

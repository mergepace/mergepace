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
  tell your agents: "When your pull request is ready, add the label `land`."
  [Land any pull request](how-to/land-any-pull-request.md) says where to put
  that line.
- **Mergepace hands out the work.** You label an issue `agent-ready`, and one
  agent takes it. No other agent gets a task that touches the same files. The
  eight parts below follow this way.

Working alone? GitHub doesn't let you approve a pull request opened under your
own account. Connect a reviewer agent, or pick **Balanced** so small changes
merge once tests pass.

**Get started** walks you through it in four screens, with a bar that shows
how far you are: the repository, your first agent, how careful Mergepace
should be, and turning it on. Then you're on **Today**. The steps left
are in **Setup** (the repository menu, or the Setup button on its row on Home): press the coloured button on the first one. A
step leaves the list when it's done. This guide has eight parts. Every detail
is in [Setup in detail](reference/setup-in-detail.md).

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
repositories; GitHub sends you back and the next screen opens. Before you go,
the screen says what GitHub will list: Mergepace reads and writes code and
pull requests to merge them. Two permissions surprise people, so each has
a line of its own: Administration (only to add the "Require Mergepace's
check" rule when you press its button, and to read whether a branch must be
up to date) and Workflows (only to put the launcher's workflow file in a pull
request when you press its button). GitHub preselects **All repositories**:
if you're not sure, pick **Only select repositories** and start with one.
The address you come back to (`/start?repo=…&step=…`) is the same after a
reload or Back. With several,
pick one and press **Use this repository**. If you just installed on two or
more, the screen asks **Which one first?** and says the others only watch
until you open them. With just one, Mergepace skips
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

Step 2 first asks **How do your agents work today?** Nothing is saved by
your pick, **Back** changes it, and the address says which one you picked, so
a reload keeps it.

- **They already open pull requests.** Mergepace merges the good ones, and
  there is nothing to connect: it goes to the land screen described below.
- **I want Mergepace to give them tasks.** Connect one agent, as follows.
- **I don't have a coding agent yet.** It opens this guide; come back after.

For the second one, press **Pick your agent**. It opens **Agents › Add an agent**: pick your
agent by its name. Its steps show what to copy and where to paste it, and the
last one says whether it has connected. Claude Code with a routine on claude.ai
is the shortest way: there is nothing to install, and one routine can build
and review ([the steps](how-to/claude-code.md)). The screen says **Waiting
for your agent to connect…** and moves on by itself once the agent asks
Mergepace for anything, no reload needed. When you open **Add an agent** from
these steps, it has **Back to step 2** and, once an agent is connected,
**Next: how careful**. If you can't change the repository's settings, step 2
starts with **Ask an admin of the repository to connect an agent.** and a link
that opens a message to send; you can still look around.

The fold **My own script, the guide, another repository** holds those links
and **I run my own script**. The script shows one line, `mergepace next`, for people who
start their agents themselves. It needs the `mergepace` program
([get it](../releases.md#get-one)), a name for the agent
(`--agent builder-1`), the server's address in `MERGEPACE_URL` and an access
key in `MERGEPACE_TOKEN`, which you make on **Agents › Access keys**. Your
agent will say there's no task yet. That's right: it means the connection
works.

**They already open pull requests** needs no agent here: you pick how careful Mergepace
should be, and it merges what they label
([Land any pull request](how-to/land-any-pull-request.md)).

## 3. How careful should it be?

Pick **Careful** (a reviewer agent reads every change, except small document
changes; the default), **Balanced** (small changes merge once tests pass, and
a reviewer agent reads bigger ones) or **Fast** (changes merge once tests
pass), then **Use this**. With all three, risky files need a person. These are the same
three choices as on **Merging**, where you can change it any time. **Use this** on
the choice already picked goes straight on to the last screen. A choice that lets
more through first says what will happen, right under it: press the button
that says it (such as **Let agents merge**) to save it, or **Keep Careful** (or whichever choice is in force) to go on
with nothing changed. Only admins of the repository can pick; everyone else
sees the choice and presses **Next**.

**Careful** and **Balanced** need a reviewer. A Claude Code routine builds and
reviews. With another agent, check the **Reviewers** row on **Agents**: if it
says **Waits for an agent**, connect a reviewer, or have a person with write
access approve on GitHub. While no reviewer is connected, this step says who
reads a change until then.

If you're the only person on the repository, nobody else can approve there,
so the question also says that a reviewer agent reads risky files. To have a
person read them, press **Add a reviewer account**.

## 4. Turn it on

The last screen is a true list of what is ready and what is missing. Each
line says what is so now, and a missing one has its button:

- **Installed**: Mergepace is installed on the repository.
- **Agent**: an agent asked for work lately, or a connection that starts
  agents is on. With none it says "One thing is missing: no agent is
  connected, so nothing starts yet." and offers **Connect an agent**. If your
  agents already open pull requests, this line is left out.
- **Tests**: "No tests yet: nothing merges until they run." until test
  results arrive on a pull request.
- **Label**: **Create the label** when agents have no label to look for.

One button, **Turn it on**, then does the rest: agents get tasks, and
Mergepace merges what your rules allow. It makes the task label when it is
missing, and asks first about anything that gets looser. You can pause it on
**Today**. To merge yourself, press **I'll merge myself** under it: agents
still get tasks, and people merge. Only admins of the repository can press
either. Press **Go to Today** once it is on.

The app has one tab for each part: **Today** (is everything fine, or what
needs you), **Work** (every task from idea to merged), **Agents** (who works
here, and how much they may do), **Knowledge** (what agents should know),
**Merging** (how careful to be before merging) and **Report** (whether it
helps).

## 5. Check setup

- **Turn tasks on** (on Setup): agents take issues with the `agent-ready`
  label. If the last screen says so, press **Create the label**.
- **Tests**: Mergepace merges nothing until tests run on pull requests. If
  Setup has the step **Run your tests on pull requests**, press **Open a pull
  request with a test run** and merge it on GitHub.
- **Who may merge**: press **Require it**. GitHub then refuses any merge that
  your rules don't allow. The two sets of rules ticked beside it are stricter:
  a change that adds a password or key can't merge, risky files wait for a
  strong reviewer, and code without a test goes back to the agent. Untick the
  box if you don't want them yet.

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

## 6. Turn Mergepace on

A new repository only watches, each one when you add several: no agent gets a
task and nothing merges. An admin turns it on with **Turn it on** on the last
screen of Get started, or later on **Today**, in **Needs you**, where **Turn Mergepace on** has a
**Turn on** button. It turns on the mode you used before Watch only, or else
Take tasks, and Mergepace asks first when that lets something go that was
stricter (**Looser:** lists what). To let only people merge, press
**I'll merge myself**, or pick **People** in **Merging › Who merges**.

## 7. Write a first task

Press **Write a first task** (on the last screen, or on Setup) and pick one of
three ready examples: a small fix, a test, or a doc. It opens a new
GitHub issue with the label and two things to fill in: what should change,
and how to tell it's done. Add a `Paths:` line when you know the files. The example's first line says
to replace its text: while it is still there, no agent is given the task and
Up next says "This task still has the example text." Write your own text and
it goes out at once. A good task looks like this:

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

<a id="7-watch-it-go-through"></a>

## 8. Watch it go through

Open **Today**. What needs you comes first. Under it, each change on its way to main has one row across four places (**Building**, **Tests**, **Review** and **Merging**), with a mark that says where it is and what it is doing. Open **Working now, up next and pull requests** under it for the lists, where your task is in one of three places:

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

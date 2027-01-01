# Setup in detail

Every detail of each setup step. For the short version, read [Getting started](../getting-started.md).


You need: a repository on your code host, admin access to it, and one
coding agent you can start (the per-agent pages under
[Help](/docs) name the ones that have a guide).

## How it works

1. Label an issue with your task label (`agent-ready` unless you change it).
2. A builder agent takes it and opens a pull request. No two agents touch the same files.
3. A reviewer agent, or you, checks it.
4. Mergepace merges it once tests pass and your rules allow it.

**Get started** has four steps: pick a repository, connect an agent, choose how
careful to be, and a short tour. If your agents already open pull requests, press
**My agents already open pull requests** and skip connecting one. The same steps
show on the **Today** and **Agents** pages while they are empty, and go away by
themselves once an agent's pull request has merged.

The repository's **Setup** (on the repository's Setup page) is one flow of up to 10 steps:

1. Run your tests on pull requests (only while no test has run; it is first, and leaves by itself once one did)
2. Connect a repository
3. Turn tasks on
4. Who works here
5. Connect your agents
6. Write a first task
7. What Mergepace does
8. Who may merge (last: it makes GitHub require Mergepace's check)
9. Usage reports (optional)
10. A second reviewer account (optional)

If your agents already open pull requests and you haven't turned tasks on, the
steps about tasks and agents are **Optional**: they aren't counted and stand
under the needed ones. Turning tasks on brings them back.

Each shows ✓ Done or ! To do and one action, or that Mergepace is checking
it. The next step you have to do holds the one filled button. The steps are
counted once, in one line such as "7 of 7 needed steps done · 1 optional left",
and Settings, Today and Agents show the same numbers. "Every needed step is done"
shows only when it is true on every page. Steps that Mergepace can't read yet say
**Checking…**, never done, and aren't counted as left. A step your GitHub
plan doesn't allow says **Blocked by your plan**: it isn't one for you to do, and
no other number has it.

**Who may merge** is done when GitHub requires Mergepace's check, or when you have
saved who may merge on **Merging**. Its card still shows the advice to make the
check required. Open it any time from Setup. It is offered as the next thing to do only after the
first merge through Mergepace. Where no tests run yet, it says "No tests run here
yet, so GitHub would refuse every merge, yours too." A step that is being checked
keeps its place, and no other button is filled meanwhile.

The other checks (tests, alerts and the rest) are below, folded under **Other
checks**.

### Optional steps

Usage reports and the second reviewer account say **Optional** and never hold
Setup open. On a server that can save agents' work, an optional step **Saved
work** comes after usage reports. **Save work as it goes** turns saving on and
opens one pull request with the script. The step says first who can read what is
saved, and afterwards which part is still missing (see
[Saved work](../../saved-work.md)).

### No tests yet

A repository that runs no tests has one more needed step, **Run your tests on
pull requests**, because nothing merges until tests run. It shows when Mergepace
saw no test results on recent pull requests and no test run on the default branch
in the last 30 days. Press **Open a pull request with a test run**, then merge
that pull request on GitHub yourself: Mergepace never does. The step goes away
once tests run.

### Missing files

Once Mergepace has looked at the repository, an optional step **Repository
files** joins the others, before the last one. It says which of the files agents
and people rely on (AGENTS.md, README, CONTRIBUTING and so on) are missing, which
of them a workspace requires, and when only some agents' own instruction files
are there, so you should add AGENTS.md. Files you turned off aren't listed, and
what Mergepace can't read says "Can't check", never "missing".

Admins get **Add them**: one press makes one task on Mergepace's list, and an
agent writes the missing files in one pull request, from the repository itself.
Before you press it, the step asks only what Mergepace can't find out: which
license (or "Not open source"), an email address for security reports, and who
owns the code for CODEOWNERS (you tick people who have write access; the file will
be public on a public repository). A question you leave empty leaves that file
out; Mergepace never guesses it. The step then says "An agent is adding them" with
links to the task and its pull request. If that pull request is closed without
merging, nothing is made again until an admin presses **Make again**.

A file that the workspace or this repository's settings **requires** needs no
press. Mergepace makes the task on its own after the next check finds it missing,
once, in any mode that hands out tasks. In Watch only the step shows what would be
added, and the task is made after the mode changes. A required license, security or
CODEOWNERS file is never made without an answer: Today shows one Needs you item
with the same questions and picks as the step, and the task is made once an admin
answers there, without opening Setup.

Mergepace writes nothing to your repository itself. The step never holds Setup
open and never blocks a task or a merge.

### When Setup is done

Once every step that isn't optional is done, Setup shows **✓ Setup is done** with
**Open Today**. An optional step left shows on Today as a quiet suggestion that
names it. Done steps leave the list and fold together, and **Setup** (on the repository's Setup page)
says **Done**: open it again there any time. If a check breaks after that, it shows
in Today's **Needs you**, saying what broke, with **Fix it** to open it on Setup
(**Open Setup** when several broke), and the bell counts it.

## 1. Sign in

Open Mergepace and choose **Sign in with GitHub**. The page is titled
"Sign in or sign up": the first time, signing in creates your account. It
uses your GitHub account, reads which repositories you can see and changes
nothing. **How it works** (above) shows on the repository's Setup until
the first steps are done. You land on the
front page, which lists your repositories, under their groups, with
problems first. It opens with one answer to "Is everything OK?": "2
repositories need you", naming the one that needs you most, or "Nothing
needs you" when none does. While some repositories haven't answered, it says
"At least 2 repositories need you" and "Still getting numbers…" instead of an
exact count. Its one filled button is **Open <repository>**, for the
repository that needs you most: it opens that repository's Setup while setup
steps are left, and it shows only while something needs you. The **Needs you**
lines sit under the **This week across all repositories** fold. With one
repository, `/` still shows the list, with **New group** above it; it opens
its Setup instead until setup is done. Every page's header shows where you are
(owner › group › repository, each a link, the group left out when it holds
only this repository). On a phone or a narrow window the header shows only the
repository; its menu leads to the rest. Its **Switch** menu lists your workspaces and
repositories and always ends with **New group**.
Until a repository is set up, the front page shows **Get started** with the
next step.

If your workspace in Mergepace has its own sign-in (your company's,
such as Microsoft Entra), **Sign in with your company** on the Sign in page asks for
your workspace's name in Mergepace and sends you to sign in there. The
first time makes your Mergepace account; next time finds the same one,
by who your company says you are (never your email). A company sign-in
alone doesn't open repositories or your workspace's pages yet: the
Sign in page says so, and **Sign in with GitHub** opens them.

If you don't see a repository you expect, it isn't connected yet. Go to
step 2.

## 2. Install the app on a repository

Where's the code? Mergepace reads your repository and posts its results
through an app you install on your code host (today, a GitHub App).

1. Click the install button on **Get started**, or the one on the
   repository's **Setup** (on the repository's Setup page).
2. Choose the organization or account, then pick the repositories.
3. GitHub brings you back to Mergepace. The repository you just installed
   is picked for you, and the next step opens.

## 3. Check setup

Where's the work? Mergepace takes tasks from GitHub issues that carry a
task label (`agent-ready` by default). Setup's **Turn tasks on** step
offers **Create the label**; **Get started**'s tour links to it while the
label is missing. You don't type anything. (A `.mergepace.yml` with
`tasks.create_label: true` on the default branch also makes Mergepace
create it, once that change lands.)

**Setup** is a flow of steps, each with the button that fixes it. Do the
step with the filled button next. If a row says no
tests were seen, add your CI and open a pull request to try it. Mergepace
merges nothing until tests run on pull requests.

Setup links to **How much agents may do** (Low, Normal or High),
which you set on the **Agents** page. A repository you add starts on **Low** (2 agents at once, 10
starts a day, 1 reviewer at once), so a small plan doesn't run out. If your
plan allows more, pick Normal or High there. You
can change it any time. A new repository also starts with **An approval counts
after main is merged in** on (turn it off in **Merging › Whose approval counts**, under **Changed less often**); a workspace, group or server that locks it off, or allows only
stricter, keeps it off. Repositories Mergepace already had keep their settings.
On a server that uses a GitHub token instead of the GitHub App, a repository
starts on **Low** too, and in **Watch only**, the first time a webhook or an agent
names it, as with the App: pick **Turn on** on Today when you're ready.

When you press **Require it** on Setup (Mergepace's check must pass before a
merge), the ticked box just below that button adds two sets of rules,
**Security basics + Tests with code**: no secret-looking text, risky files
need the strong reviewer, and code without tests is sent back. It comes with
**Require it** because that is when Mergepace's check starts to count, so it
adds no step of its own. Untick it if you don't want them; you can add or
remove each on the **Knowledge** page, under **House rules**.

If the server's settings file lists workspaces (`orgs:`), whoever runs
the server also sees **Waiting for GitHub to confirm** on Setup for each
account it names that the app isn't installed on yet. Press **Install on
GitHub** and install the app there: the account joins its workspace, and
the repositories the file lists for its groups join them, as soon as GitHub
confirms. Nothing else to do; the step goes away by itself.

If your code host has no merge queue, Setup also shows **Ready pull requests
are tested together in a train**, among the optional steps: each pull request
merges on its own meanwhile. It tells you what keeps Mergepace's merge
train off: your CI doesn't run on pushes to `mergepace/train/**` (the row
says what to add), or your code host wants branches up to date before
merging (the row says what to turn off). See
[Merge queue](../../merge-queue.md#what-a-train-needs). Nothing to do if you
don't want trains: set `merge.train` to `off` and the row goes away.

If a green status was left out only because the account that posted it also
made commits in a pull request (your CI posts with the same account your
agents use), Setup shows **Mergepace ignored a green status from** that
account, naming the status. It shows only then, and goes away once the
pair is trusted or the status isn't left out any more. Repository admins get
**Review it**: it opens **Test statuses you trust** (**Merging › For engineers**) with the
status and account filled in. Press **Add**, read what gets looser, and press
**Trust it** to trust the pair; nothing is saved before that. Anyone else sees
the row without the button. See
[Trusted CI statuses](merge-rules-in-detail.md#trust-your-own-cis-status).

Next: set the rules for who may merge (optional).

## 4. Set merge rules

Nothing to do to start. A repository that never chose rules gets the default, which the **Merging** page shows: failing tests block a merge, risky
files need a person or a reviewer agent, and the rest follows the rule you
choose. Open **Merging** when you want a different set, or read
[How to set merge rules for a solo owner](../how-to/set-merge-rules-solo.md).
Nothing gets looser without a confirmation that lists what changes first.

Next: add an agent.

## 5. Add an agent

The short way, for an admin of the repository:

1. On the repository's Setup page, in **Setup**, press **Pick who works here** (step 4; it opens **Who works here**, on **Agents › Connections › A ready-made team**).
2. Press **Pick** on the answer that fits your team. Mergepace suggests one.
3. Press **Save**.
4. Press **Add an agent**.
5. Paste the one line into a Claude Code scheduled task as its prompt, and add its API trigger.
6. Paste the trigger's **Fire URL** and **Token** under the line, then press **Save**.
7. Wait for **Connected**. Mergepace tests the agent once and shows the result there, or what to fix.

### Details


If you're an admin of the repository, open **Agents › Connections › A ready-made team**
(**Setup** (on the repository's Setup page) links to it). Mergepace suggests the answer that fits
what is connected and shows one short list before it saves: what turns on, what it costs (agent starts a day for each role;
usage is measured after the first week), and anything that gets looser,
listed first as "Looser:" lines. Press **Save**, or **Change** to pick
another answer:

- **Just me**: builders take tasks. No planner and no improver start.
- **Small team**: builders, reviewer agents, and a planner that answers
  their questions.
- **Full team**: Small team, plus a planner that writes tasks and an
  improver that looks for improvements every 6 hours.

Who works here sets only which agents run. It never changes your merge
rules. Who may merge and who approves agents' pull requests is set on **Merging**: see [How to set merge rules for a solo owner](../how-to/set-merge-rules-solo.md).
A repository that keeps Mergepace's defaults shows as **Just me**. When
nobody but you can approve on GitHub, the page recommends **Small team**
instead and says why: agents open pull requests under your account, and
GitHub doesn't let you approve your own.

Settings that match none of these show as **Custom**. If a role your
team needs has no agent yet, **What this repository needs** shows it
with **Add**, and after saving the page goes straight on to adding one.

Then open **Agents**. **Add an agent** leads with **One routine for every
role**: one line to paste as the prompt of one Claude Code scheduled task.
The page lists the roles that routine serves, taken from your Who works here answer
(builder and reviewer if your settings match no answer, plus
the planner and improver when they are on), so you never type them. Mergepace
starts the routine when there is work and tells each run what to do. Add the
task's API trigger, then paste its **Fire URL** and **Token** in the form
under the line and press **Save** ([the steps](../how-to/claude-code.md)). The
routine runs as you, so only an admin of the repository, signed in, can
connect it; others see "Ask an admin of this repository to connect it".
Right after you save it, Mergepace tests it once: the Agents page shows
**Testing…**, then **Connected**, or what to fix.

To have Mergepace call your own service instead, fill in the **Webhook** form
under **Add an agent › Another agent** ([the steps](../../launchers/webhook.md)).

For a worker on your computer, or your CI, pick your agent, then the place
under **Where does it run?**. Each has its own steps; the page shows them. In
short, for a worker:

1. Choose where the agent runs (your agent tool's scheduled tasks, or a
   command-line agent on your machine; see [docs/agents](../../agents/) for
   per-agent steps).
2. Copy the one line the page shows, and run it where the page says. It
   installs Mergepace's worker and connects it to your account.
3. The page shows **builder-1 is connected** (or the name it gives your
   agent). Keep that name: it is how Mergepace tells agents apart.

You don't copy an access key. The worker gets one when you sign in, and
each run of your agent gets its own short-lived start key. A reviewer run
started by your agent tool's scheduled task gets its own short-lived
approval key from Mergepace the same way (only for the account the
launcher runs as, and only through the connector), so its approvals count
even when your builders use the same account.

If you turn on the planner (**Agents › Planner**), routines and
webhooks you add from then on also answer builders' questions; the
**Agents** page says so. If none of your agents can plan, **Setup** shows
**Turn on a planner agent**. While the planner is off, **Setup** suggests
it once a builder's question has waited more than an hour.

If your server has a worker image, the **Agents** page can also give a
`docker run` line instead; see [the worker container](../../worker-container.md).

Next: check that it works.

## 6. Write a first task

Check it works. Once the agent is connected, **Get started**'s tour and
Setup offer **Write a first task**. It opens GitHub's new-issue page with
the task label and a `Paths:` line already filled in. If the tour says to
create the label first, do that on Setup, then come back.

A task is an issue with the task label, opened or labelled by someone
with write access to the repository. An issue someone else opens becomes
a task once you (or anyone with write access) add the label; a label
added by an issue template on their issue doesn't count, and neither
does the urgent label unless someone with write access added it.
If one of your issue templates adds the task label, the urgent label or
the question label, **Setup** names the template and links to it: remove
the label from the template. (The question label from a template would
hold every new issue back until someone answers.)

Write a task so an agent can start without asking you anything:

```
Add a link to the privacy page in the footer.

Paths: web/templates/footer.html, web/static/footer.css

Done when: the footer shows "Privacy" and links to /privacy, and the
page tests pass.
```

- **Paths:** the files the agent may change. Mergepace uses them so two
  agents don't edit the same file at once. Always add this line.
- **After: #N:** optional. The task waits until issue or pull request
  #N is done.

Submit the issue. When an agent takes it, the page opens the repository's
**Today** by itself.

More on this in [How to write a good task](../how-to/write-a-good-task.md).

Next: watch it happen.

## 7. Watch it go through

Open the repository's **Today** tab. What needs you comes first, then
one row for each change on its way to main; **Main**, at the end of the line,
says whether its tests pass. Under **Working now, up next and pull requests**,
your task moves through:

1. **Up next**: the task is waiting for an agent.
2. **Working now**: an agent has taken it and holds its files. The hold
   renews while it works, so a silent agent loses it after a while.
3. **Pull requests on their way**: the agent opened a pull request. Its row
   says where it is (tests running, waiting for a review, ready to merge)
   and who merges it. If it needs people, it also shows once under **Needs
   you**.

Once it merges, the task closes and **This week** counts it. The **Work**
tab shows the same trail as a board: **Up next**, **Working**, **Tests
and review**, **Merging**, **Merged today**.

If agents may decide which ideas get built (**Agents decide** under
**Agents › Planner**, under **Changed less often**, **Who accepts ideas**), a task whose **Paths:** line is missing, or could change agent
rules, `.mergepace.yml` or CI, waits under **Needs you** instead of
**Up next**. Look at it, then press **Allow**, and an agent can take it.
You need to be signed in with GitHub and have write access to the
repository. A task whose **Paths:** line Mergepace can't read has no
**Allow** button: correct the line on the issue.

**Working now** lists every agent at work, including the reviewers and
fixers Mergepace starts by itself. When nothing seems to happen, the
**Next:** line under it says why and what comes next, for example "Next: a
reviewer starts when tests pass on #12", "Next: nothing until you add a
task", or "Waiting: No more agent starts today: 24 of 24 used. Raise “Agent starts a day” on Agents › How much.", with what to do about
it. A quiet page with a **Next:** line is waiting, not broken.

A new repository starts in **Watch only** ([modes](../../modes.md)): Mergepace
hands out nothing and no agent starts, so your task stays in **Up next**.
The last step on **Setup**, **What Mergepace does** (**Agents take tasks**), asks you to choose:

- **Let agents take tasks now** (recommended): agents get tasks and start;
  people still merge (**Hand out work**). The card shows what Mergepace will
  now do ("Looser:") above the button.
- **Just watch first**: Mergepace stays in Watch only and shows what it
  would have done. The card moves to the done list and keeps the **Let
  agents take tasks now** button for when you're ready.

Only the repository's admins can choose; anyone else sees who can. To let
Mergepace merge what the rules allow too, pick **Mergepace** under **Merging › Who merges**.

If the pull request is ready and the rules allow an agent to merge it,
Mergepace merges it itself, on the exact commit it checked. You can turn
that off in **Merging › Who merges**, under **Changed less often** (**Who presses merge**: **Mergepace** or **The agent that built it**; the rules are the same for both).

Next: check the Report after a few days, and read
[Concepts](../concepts.md) for what each state means.

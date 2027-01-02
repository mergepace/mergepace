# Troubleshooting

Each entry gives the message you see (or the situation), why it happens,
and what to do. The wording matches what Mergepace and the agents show.

## An agent asked for its next task and got nothing

<a id="no-labelled-tasks"></a>
**"No open issues are labelled "agent-ready"."**
There's no task yet. Write one with the label, or check the label name in
**Work › Where tasks come from** (the GitHub issues row).

<a id="no-task-sources"></a>
**"No task sources are on for this repository; turn one on in Work"**
Every place tasks come from is turned off. An admin opens **Work › Where tasks come from** and turns one on: GitHub issues with the task label, **Mergepace's own list**, or **Your own tool**
(the webhook). The last two are under **Changed less often** in the panel of the
task tools.

<a id="webhook-tasks-wait"></a>
**Tasks sent to the webhook aren't handed out.**
The webhook puts its tasks on Mergepace's list. In **Work › Where tasks come from**, turn on **Mergepace's own list** too. To check that requests arrive,
press **Test** on the Webhook row, in **Your own tool**: it shows when the last one arrived and what
it did, or "No request has arrived yet."

<a id="all-taken"></a>
**"Every ready task is already taken."**
Every task is being worked on. Wait, or add more tasks.

<a id="files-in-use"></a>
**"Every free task touches files already in progress. Try again after the next merge."**
The free tasks share files with work in progress. Nothing to do: try again
after the next merge, or give the task narrower `Paths:`.

<a id="waits-for-other-tasks"></a>
**"Every free task waits for other tasks to be done first (its "After:" line)."**
Those tasks finish first. Check the `After:` line on the task.

<a id="after-missing"></a>
**"1 task names an After: issue that doesn't exist: #5200 (After #999). Fix its After: line."**
The task's `After:` line has a number the git host says isn't there (a typo,
or a deleted issue), so the task would wait forever. Open the task (#5200 here)
and correct or remove the `After:` line. Mergepace checks again within 15
minutes. If the line says "can't read it" instead, the git host couldn't be
asked just now, and it tries again by itself.

**"#5577 blocks 3 tasks (#4129, #5580, #5586), and isn't a task for agents."**
Those tasks' `After:` lines name an open issue that isn't a task for agents,
so they wait for it. Mergepace shows one row for the issue, not one for each
task. Do the issue, make it a task, or remove it from the `After:` lines:
all the tasks listed are handed out again.

<a id="nothing-to-start"></a>
**"Nothing to start: 5 tasks wait for files of PR #4596, 4 for an Allow (#5003), 2 for their Paths or After: line to be corrected (#4919)"**
Mergepace has ready tasks, but none can be handed out now, so it starts no
agent. Each reason names the first task it holds, in brackets. What to do
for each:

- **an Allow**: allow the task on **Today**.
- **their Paths or After: line to be corrected**: fix the task's `Paths:` or
  `After:` line, or give it narrower `Paths:`.
- **a person (set aside)**: read the task's last comments and press **Hand it
  out again** on **Today**, see [given back](#given-back).
- **a claim just given back**: nothing to do. It's handed out again after a
  short wait.
- **their issue to be closed (done by a merged pull request)**: close the
  issue.
- **a stronger agent**: add a standard or strong agent under **Agents**.
- **an After: issue that doesn't exist**: fix the task's `After:` line, see
  [a missing After: issue](#after-missing).
- **files of PR #N** or **the tasks they come after (After:)**: nothing to
  do. Mergepace hands them out once the pull request is merged or the tasks
  are done, see [files in use](#files-in-use) and
  [waits for other tasks](#waits-for-other-tasks). These are folded past
  four: "N more for files or the tasks they come after (After:)".

<a id="needs-stronger-agent"></a>
**"Every free task needs a stronger agent than this light one; leave them to it and stop here."**
Only a stronger agent can take what's left. Add a standard or strong agent under **Agents**.

<a id="label-gone"></a>
**"No free task still carries the "agent-ready" label."**
The tasks lost their label, or were closed. Put the label back on an open
task.

<a id="main-passes"></a>
**"Tests pass on main, so there is nothing to fix."**
Fine: fix-main has nothing to do. Ask for the next task.

<a id="main-failing"></a>
**"Tests are failing on main, so this task comes before any other."**
Or, naming the run that failed: **`"ci" failed on main, so this task comes
before any other.`** Mergepace is handing out the fix for main first. Your
agent should take it and change only what the fix needs.

<a id="agents-on-hold"></a>
**"Tests are failing on main and <name> is fixing them. Merges wait for the fix; call next_task for other work."**
The agent asked for the fix-main task, and another agent (or its open pull
request) already has it. Work goes on while main is red: `next_task` gives
the agent another task. The top of Today names the failing run, such as **"ci" failed on main** (or says **Tests are failing on main** when the run has no name) and says that
merges wait for the fix. Press **See the failing run ↗** there; merges start
again once main passes.

<a id="ran-again-after-main"></a>
**"Ran #N's tests again: they failed while main was broken."**
A pull request's tests failed while main was failing, so the failure may not
be the pull request's own. When main passes again, Mergepace merges the
default branch into that agent's pull request itself, once per commit, so
its tests run again on a working main. No agent is started. It needs
**Mergepace updates it first, when it can?** set to **Yes** (**Merging › A
change falls behind or conflicts**) and agents allowed to start; with it off, nothing is updated and the pull request waits as before. At most
three pull requests are updated each time main turns green.

<a id="no-fixer-update"></a>
**"#N can't merge yet: its tests fail. Nobody is on it now."**
The same lines show on Today, under Needs you, and on the change's own
page. On Today › Needs you there are two buttons: **Start an agent again**
(anyone with write access; one run, inside "Most agents at once" and the
day's starts, and a double press starts one; if a limit, a pause or a
missing connection stops it, the answer says which) and **See the failing
test**. The change's own page has the same lines and the same
**Start an agent again**, for the same people; someone without write access
sees the lines and no button, and can ask someone who has it.
Every builder started for the pull request's commit stopped without a fix,
often because the failure isn't its own (a flaky test, a slow runner's time
limit) or the files it needed were held by another pull request. Mergepace
then merges the default branch into that pull request itself, once per
commit, so its tests run again on the latest main and a new builder can be
started if they still fail. It needs **Mergepace updates it first, when it
can?** set to **Yes** (**Merging › A change falls behind or conflicts**) and
agents allowed to start, and updates at most three pull requests at a
time. If the branch is already up to date, nothing changes: read the
builders' comments on the pull request, then push a fix or close it.

<a id="waits-for-main-failed-while-red"></a>
**"#N waits for main to be fixed: its tests failed only while main's tests were failing."**
A pull request's tests failed while main was failing, so no builder is
started for it and it doesn't show "No fixer is coming". Those failures don't
count toward its tries. When main passes again its branch is updated (see
above) and its tests run again; if they fail then, a builder is started as
usual. A builder started for it that finds the same test failing on main
gives the start back and pushes nothing.

<a id="changes-in-files-agents-never-edit"></a>
**"Changes were asked on #N, which changes … (agents never edit these files), so no builder is started for it. A person pushes the change."**
The pull request changes agent rules (such as `AGENTS.md`), `.mergepace.yml` or
CI files, which agents never edit, so a builder couldn't fix what the review
asked for. Needs you names the files and says to push the change yourself;
no builder is started or counted for it. Push the fix to the pull request's
branch, or ask for the changes again if they are no longer needed.

<a id="agent-not-known"></a>
**"This agent isn't known here yet. Ask an admin to accept it on Agents."**
The repository has **Only agents you know** on and this agent name is new
there. An admin presses **Accept** next to it under **Needs you** on
Today; then ask again. If you don't know the agent, leave it: it gets
no work. See [Concepts](concepts.md#only-agents-you-know).

<a id="say-which-repository"></a>
**"Mergepace is installed on many repositories; say which one (repo: owner/name)."**
Your command or agent didn't name a repository. Add `--repo owner/name`.

<a id="no-repository"></a>
**"You have no repository with the Mergepace app installed where you can work."**
Install the app on a repository you can push to, then try again.

## Work stays stuck

Stuck work shows under **Needs you** on Today with why and what to do. When it stays
stuck, Mergepace can also work out the cause and tell you, or fix what is
safe: see [When work gets stuck](how-to/when-work-gets-stuck.md). If a
model helper isn't answering, see
[Model connections](reference/model-connections.md#when-it-doesnt-work).

## A limit holds work back

Mergepace tells the repository's admins (the **need you** button at the
top of every page, and **Needs you** in the account menu) when one of
these limits holds work back, and shows the same message at the top of the
repository's **Today**. It never raises a limit by itself.

Where the limit is a number (**Agent starts a day**, **How many at once?** for
reviewers,
**Agents at once**), admins see **Change it** next to the message.
It opens the **Agents** page, where the same numbers are under **Agents at once** and **Reviewers**: pick a higher
value from the list (the current one is picked already; the higher ones are
under **Looser:**) and press **Allow more**. Mergepace shows what changes
before it saves.

<a id="starts-almost-used"></a>
**"20 of the 24 agent starts a day in acme/app are used."** Most of the
repository's **Agent starts a day** are used (80% or more). Agents keep
starting until all are used. You get this once a day at most.

<a id="starts-used-up"></a>
**"All 24 agent starts a day in acme/app are used up until 8 Nov 14:20 UTC."**
Without a limit set, it reads "The agent starts a day in acme/app are used
up, …". The day is the last 24 hours, so a start is allowed again once the oldest
one is a day old. Agents already working finish their task. To allow more,
press **Change it** next to the message on **Today**, or raise
**Agent starts a day**: **Agents › Agents at once**, under **Changed less often**. You get this
once a day at most.

<a id="limit-holds-work"></a>
**"Work in acme/app has waited 45 min: …"** Another limit has kept waiting
work (a review, a fix, a ready task) waiting for more than 30 minutes. The
rest of the message says which one:

- **"… at most 2 at once, “How many at once?” under Reviewers on Agents"**: wait for a
  reviewer to finish, or press **Change it** next to the message on
  **Today** for more reviewers at once.
- **"Waiting for a free agent: 2 of 2 are working."** (the long words,
  "… has as many agents working or starting as “Agents at once” allows",
  are under **For engineers**; for reviewers it says "a free reviewer"): wait for an
  agent to finish, or press **Change it** next to the message on
  **Today** for more agents at once.
- **"… near their hourly limit"**: starts go on as the hour passes. To
  start more at once, add another launcher on the **Agents** page.
- **"… the code host's API limit"** or **"The code host is limiting
  Mergepace's requests until 15:04 UTC"**: the
  message says when the limit resets ("Wait for the reset at 15:04 UTC").
  Nothing to do: agents start again by themselves then.

You get one message for each time a limit holds work. Pauses, **Watch
only**, failing tests on main and CI that isn't starting send their own
alerts, so they don't send this one.

<a id="github-api-limit"></a>
**"GitHub's API limit for this installation is used up until 13:00 UTC (in 8
min). Numbers are from 12:41 UTC (11 minutes ago) and update after the reset;
agents keep the tasks they hold."** This note on **Today** means
Mergepace has made all the calls to GitHub it's allowed this hour, so it
makes no more until the time it names. Until then the numbers on the page
don't change, no new agents start, and agents already working keep their
tasks. Nothing to do: everything picks up by itself after the reset.

## Work waits and no agent starts

Mergepace checks itself after each claim, merge, CI result and agent start,
and fixes a stalled team by itself where it can: it starts one builder when
a task is free and no agent works (at most one every 30 minutes), checks a
merge again, ends a merge stop that should have ended, and names what keeps
agents from finding a task. Only when that didn't help does a line show
under **Needs you** on **Today** (after 10 minutes) and in `repo_status`'s
`held`:

<a id="watchdog-idle"></a>
**"1 task ready and no agent working: Mergepace started a builder at 14:05 UTC and none is working. Open Agents › Connections and press Test."**
The builder Mergepace started didn't get to work. Open **Agents › Builders** (or **Reviewers**) and check the launcher: is it paused, broken, or out of runs? Press
**Test** on it.

<a id="watchdog-merge"></a>
**"Pull request #5 is green and approved but didn't merge: …"**
Mergepace checked the merge again and it still didn't happen. The rest of
the line is the merge answer: it says what's missing. Open the pull request,
or merge it yourself if you agree.

<a id="watchdog-stop"></a>
**"Merging is still stopped though main's tests pass. Check the merge stop on the repository page."**
The stop after a bad merge should have ended. Press **Resume merging** on
**Today** if main is fine.

<a id="watchdog-clash"></a>
**"The last 3 agents started found no task: #12 waits for internal/a.go, held by PR #40."**
The free tasks wait for files another pull request or claim holds. Merge or
close that pull request, or give the task narrower `Paths:`. When Mergepace
can't name the clash, the line says what the agents were told ("no free
task"), or ends "and Mergepace couldn't say why". It isn't shown when they
only came while enough agents were working: nothing is wrong then.

<a id="given-back"></a>
**"#40 waits for a person: builders gave it back twice with no pull request. …"** (also "1 task waits for a person: builders gave it back twice (#40)")
Two builders in a row took the task and gave it back without a pull
request, so Mergepace set it aside rather than hand it out again every few
minutes. The line lists what is still unchecked in its **Done when**, and
what the builders said when they gave it back (their own words, or "no
reason given"). Read that and the task's last comments: if it is already done, close the issue; if not,
make the task clearer if it needs it, then press **Hand it out again** on
**Today** (changing the task's `Paths:` line hands it out again too; a
comment or other edit doesn't). A task built in slices (pull requests that say
"Part of #40") or with a question on it is not set aside for this. A task whose runs stopped three times in a
row with nothing pushed is set aside the same way, and the line says "its runs
stopped", not that builders gave it back. A stop (a crash, a time limit, no
credits) is not counted as a give-back or as a failed review: the next agent
continues, and a reviewer run that stopped is started again at once. See [tasks](../tasks.md#when-builders-give-a-task-back-with-no-pull-request).

<a id="facts-unread"></a>
**"Mergepace couldn't read acme/app's pull requests and tasks just now, so no agent started. It tries again on its next run."**
GitHub didn't answer. Nothing to do: Mergepace tries again by itself. When
Mergepace's own budget at GitHub is low, the line says so and until when.

<a id="no-reason"></a>
**"Mergepace couldn't say why no agent started"**
A task was free and Mergepace started nothing without saying why. That's a
bug in Mergepace, and the server logs it as an error. Tell whoever runs
Mergepace (or open an issue), with the time.

## An agent's claim ended

<a id="claim-expired"></a>
**"No active claim with that ID. It may have expired; ask for your next task again."**
The agent went quiet for too long, so Mergepace freed its task. Ask for the
next task again. If this keeps happening, check the agent is running and
renewing its claim.

<a id="claim-quiet"></a>
**"#40 is held by …, which is quiet for 1 h."** (under **Needs you** on Today, and "○ quiet for 1 h" in **Working now** and on **Agents**)
The agent holding the task hasn't been heard from for 30 minutes or more.
All three places show the same time. Check the agent is still running: if it
isn't, the task frees itself when its claim runs out, and another agent can
take it.

<a id="approvals-refused"></a>
**"Reviewer runs can't approve PR #N here: they sign in as the builders' account."** (under **Needs you** on Today)
Or, when a reviewer did look: **"Reviewer runs found nothing blocking on PR #N, but their approvals can't count here: they sign in as the builders' account."**
An account that also claims tasks here can't approve, so Mergepace gives its
reviewer runs nothing to review, or refuses their approval. Starting them
again gets the same answer. Approve the pull request
yourself on the code host (if a person opened it, ask someone else), or fix
the reviewer setup on the **Agents** page.

<a id="reviewer-no-key"></a>
**"Your reviewer launcher's last two runs got no approval key, so their approvals don't count here."** (on **Setup**; on the board: "Reviewer is getting no approval key for its runs …")
Two reviewer runs in a row had their approval refused, and neither had an
approval key to approve with: `start_info` gave it none, or the run asked
`start_info` a second time after its key was given and got none that time.
One such run alone doesn't stop reviewers. Check that the launcher's task is
still the one setup line and that its `runs_as` is the account its runs sign
in as, then pause and resume the launcher on its row on the **Agents** page.

<a id="reviewer-held"></a>
**"Reviewer is signing in as the same account as your builders …"** or **"Reviewer is getting no approval key for its runs …"** (on the board, as why no reviewer starts)
Mergepace stopped starting reviewers through that launcher because its last
runs' approvals were refused. This hold clears on its own: 30 minutes after
the launcher's last reviewer run, Mergepace starts one more. If that run's
approval counts (or it is handed a review), reviewers start as usual again;
if it is refused too, the launcher is held again for another 30 minutes. A
run refused while GitHub wasn't answering (its API limit was used up, or it
couldn't say whether the launcher's maker still has write access) doesn't
hold the launcher at all, so a short GitHub outage needs nothing from you.
If the hold keeps coming back, fix the setup as its message says; pausing
and resuming the launcher still starts it again at once.

<a id="claim-held"></a>
**"Another agent (…) holds this task until …. Only a session of the same account can take it over."**
Another agent has it. Pick another task, or wait until its claim ends.

<a id="claim-active"></a>
**"… is still working on this task (last news … ago). Pick another task."**
The agent is active. Pick another task.

<a id="handoff-pending"></a>
**"#40 was finished and pushed to …, but its pull request was never opened."** (under **Needs you** on Today and in `repo_status`)
A builder finished the work and pushed its branch, but couldn't open the pull
request (the code host kept refusing it). Mergepace saved that, so the task's
files stay held and nobody builds it again. The next builder continues from
that branch and opens the pull request. To do it yourself, open a pull request
from the branch the line names; the item goes away once it is open. The
builder's own one-line reason is shown in quotes, as plain text. A saved
branch nobody finishes ends by itself after a week.

An agent on your own computer can push but never open a pull request, so this
comes back for each of its tasks until Mergepace may open them: an admin sets
**Merging › An agent can't open its pull request** to **Yes**. Approving a new
computer that builds does that for its repositories, and says so first.

<a id="agent-cant-work-yet"></a>
**"Codex on build-1: … It can't work yet: Codex stopped without doing anything. It said: …"**
(**Agents › Connections**, and the last step of **Add an agent**)
Mergepace runs an agent on a computer once, with one short question, before it
gives it work. It failed, or a later run ended as soon as it started. The quote
is the agent's own last message. Fix that on the computer, for example by
running the agent there by hand. The line says when it is tried again; to try
it at once, press Ctrl-C in the window where `mergepace work` runs and start
it again.

**"Out of credits. The work on 4 tasks is saved. Agents start again about 15:45."**
(the "Waiting:" line on Today, in your time zone)
Agents stopped partway and their tasks wait for the next run, which continues
from the work that was saved. It is one line for all of those tasks, not under
**Needs you**: there is nothing to press. The time is when the credits come
back, as the agent's last report said. With no time known, the line says
"Mergepace tries every hour", and the first try is 30 minutes after the stop.
When the agents stopped for another reason (a crash or a time limit), the line
says so and the next agent continues the work. A task whose runs stopped three
times in a row with nothing new saved is not in the line: it waits for you
under **Needs you** (hand it out again).

**"The agent on #40 stopped before it finished. The work it pushed is saved on …."**
The agent ended partway (it ran out of credits, crashed or reached a time
limit) after pushing some of its work. The next builder continues from that
branch, so there is nothing to do. Mergepace never opens a pull request from
such a branch itself, because the work may be half-done. When Today's
"Waiting:" line already covers the task, this item isn't shown as well.

Where agents may take tasks, Mergepace opens a finished branch's pull request
itself (`handoff.open_pull_request`, on unless someone turned it off:
[reference](reference/settings-file.md#handoff)). In a repository that was
just told about it under **Needs you**, it starts 24 hours after that notice,
or at once after **Keep it on**. It opens it at once, and tries again after the repository's next events
or every 10 minutes, 5 times in all. If the line stays after that, GitHub kept
refusing it: check that the GitHub App may write pull requests, and that the
branch has commits the default branch doesn't, then open the pull request
yourself.

## A pull request won't merge

<a id="ci-not-starting"></a>
**"CI isn't starting on pull requests."**
Checks are queued and none starts, so nothing can merge. See
[CI isn't starting](ci-not-starting.md): no runner has the job's labels, the
branch is on an older workflow, or your Actions minutes ran out.

<a id="tests-failed-names"></a>
**"Tests failed: TestX and 2 more"** in a task's **What happened**.
CI finished on the pull request and those tests failed. Mergepace names the
first test and says how many more; the line below lists up to three. When it
hasn't read the tests' names (it reads them only when it starts an agent to
fix the failure), it names the CI job that failed instead. A failure from
before Mergepace kept these names, or one whose job it never heard about,
says only **Tests failed**: open the pull request's checks on the code host
to see which test it was.

<a id="behind-main"></a>
**"… is approved and held … only because main moved under it, and nothing will update its branch."**
The pull request is approved, but its base branch moved, and nothing is
coming to bring it up to date: no merge train, no branch update by
Mergepace and no builder. Stuck shows it after 30 minutes with the fix that
fits: let Mergepace update it (**Merging › A change falls behind or
conflicts**), make CI run on
pushes to the merge train's branches (Setup shows the line to add), or press
**Update branch** on the pull request.

<a id="waiting-for-you"></a>
**"Waiting for people"** on Today, next to the pull request.
Someone has to approve it. Approve it on the code host, or change the
rule under **Merging** if no one else can.

<a id="only-you-approve"></a>
**"Only you can approve pull requests here, and agents open theirs under your account, so you can't approve those."**
Your rules ask for a person, but only you can approve, and you opened
the agent's pull request. Choose **A reviewer agent**, or add a reviewer
account under **Agents**.

<a id="too-few-approvers"></a>
**"Only 1 other person can approve here"**, while the rule asks for 2.
The rule asks for more approvers than exist. Choose a smaller number, or
choose **A reviewer agent**.

<a id="tests-not-passing"></a>
**"Tests not passing"** (on the rule's line under **Merging › Folders with their own rule**).
Tests are failing, still running, or none have run. Fix the failing test,
wait for the run, or add CI under **Setup**.
While they are still running, `can_merge` says "Waiting for tests to
finish.": nothing to change, ask again once they have passed.
When they failed and only they stand in the way, it says "Its tests fail.
Fix them on its branch, then ask again when they have finished.": the
agent fixes them, no person needs to change the rules.
When no test has run on the commit at all, it says "No tests have run on
this commit. Start them, or add a test run, then ask again.", and when they
were stopped or cancelled, "Its tests were stopped. Run them again.". The
pull request's check, its page and **Needs you** say the same. "These rules
don't allow merging it. A person can change the rules." is left for rules
that wouldn't let it merge even with passing tests.

<a id="fix-main-not-recognised"></a>
**"This pull request says it fixes main, but it isn't on the branch Mergepace gave the fix-main task, so it waits like any other."**
While tests fail on main, only the fix-main task's pull request may merge,
and Mergepace knows it by the branch the task names (the task's text says
which), never by what a pull request says. Writing "Fixes
mergepace:fix-main" in the description isn't enough. Such a pull request
doesn't stop Mergepace from starting a fixer either. **Needs you** names
it ("Main is broken, and PR #35 says it fixes it, but it isn't on the
branch Mergepace gave the fix-main task, …") with what to do: move its
change to the branch the fix-main task names, or close it.

<a id="waiting-for-files"></a>
**"Waiting for PR #N: it holds files #M changes, so no builder is started for #M until it is done."** (or "Waiting for builder-2 on #796 …", under **Needs you** on Today)
Another pull request or another agent's claim holds the files this fix
changes. Nothing to do: a builder starts by itself. For a pull request,
that is once it is merged or closed (merging it frees the files sooner);
for an agent's claim, once that agent gives the claim back or opens its
pull request.

<a id="ci-not-its-own"></a>
**"CI failed on PR #N, but not because of its change (…). No builder is started for it."** (under **Needs you** on Today, and in `repo_status`)
Every test that failed on the pull request also fails somewhere else, so
fixing the pull request wouldn't help. The line gives the reason: main is
broken ("Fails because main is broken: waits for the fix"), other open pull
requests fail the same tests ("waits for the shared fix"), the test is
known to be flaky ("re-run"), or the run was cancelled or lost its runner
("CI didn't finish: re-run"). For the first two, nothing to do: once the
cause is fixed, a builder starts if the tests still fail. For the other
two, re-run the failed checks on the pull request on
the git host. If Mergepace can't tell, the failure counts as the pull request's own and a
builder is started as usual.

<a id="risky-files"></a>
**"Risky files"** or **"Security alert open"**.
The pull request changes a risky file, or the repository has an open
security alert. The rule asks for an approval, as set under **Merging › Risky files**.
When Mergepace can't read the alerts, usually because they are off, it goes on
as if one were open, as it can't tell that the change is safe. If nothing else
holds the change, the check says **Needs a person: turn on security alerts**,
and **Needs you** on Today has one line for all the changes it holds. Press
**Turn them on in GitHub** and turn on **Dependabot alerts** there (free, for a
repository admin). If they are on already, accept the Mergepace app's request
to read them on GitHub. Each change is ready at its next check.
The default risky files include files that steer agents, CI, dependencies
and where packages come from, submodules (`.gitmodules`), and files that run
code (such as a `Makefile`, Git hooks or a dev container); see the
[merge rules](../merge-rules.md#the-easy-way-one-answer) for the whole list.
A file can be risky because of a line Mergepace found in the repository's own
files, not one you typed: dependency files, database migrations, and paths
with an owner in `CODEOWNERS`. **Merging › Risky files** counts the risky files Mergepace found in the repository and lists what else it found, with where
each came from. To stop a found entry counting, a repository admin opens
**Merging › Risky files**, then **Found files that are not risky** under
**Changed less often**, and adds the entry there, one a line. It asks first,
because it is less strict. To count it as risky again, take it off that list.
You can also change or remove the file the entry came from.
When the workspace holds this, nobody can change it here and the page shows
**Set by the workspace**: only workspace admins can change it. When it allows
only stricter, only the entries it doesn't treat as risky itself can be added
to the list. If the page says Mergepace
can't read the settings above the repository, nothing can be turned off or
on: try again in a minute.

<a id="found-unreadable"></a>
**"Mergepace can't read the risky files it found in this repository just now"** (with **"Risky files"**).
Mergepace keeps the risky files it found in its database, and couldn't
read them. Until it can, it treats every file as risky, so no pull request
merges on a weaker rule by mistake. It clears by itself once the database
answers again. If it lasts, ask whoever runs Mergepace to check the
database.

After a **Risky files** decision, it can also say **"Mergepace was still reading the risky files it found in this repository just now … Try again shortly."**
Nothing is wrong: another read of the repository was still running, so every file
counted as risky for that answer. Ask again shortly, and it clears.

<a id="merging-off"></a>
**Merging is off.**
With **Who presses merge** set to **The agent that built it** (**Merging › Who merges**, under **Changed less often**), Mergepace won't
merge agents' pull requests. Merge it yourself, or switch it back on.

<a id="waits-for-question"></a>
**Mergepace doesn't merge a pull request whose task has a question waiting.** (Mergepace's log says "Waits for the question on #7: answer it and remove the needs-answer label, or merge it yourself.")
The pull request closes a task (its description says "Closes #7" or
"Fixes #7") that still has the question label (`needs-answer` unless
your repository picked another), so Mergepace doesn't merge it yet: the
agent may still have work to add once the question is answered. Answer
the question on the task and remove the label; the next check merges
it, with nothing else to do. Or merge it yourself on GitHub. `can_merge` refuses it for the same reason, with the same words, until then. A pull
request that says "Part of #7" isn't held: it is only part of the task.
If Mergepace can't read which tasks have the label, it doesn't merge
either, and checks again later.

<a id="names-no-task"></a>
**"Mergepace doesn't merge this pull request: it names no task an agent claimed. Write "Part of #N" or "Fixes #N" for its task in the description, or merge it yourself."**
The agent's pull request doesn't name, in its description, the task it
claimed through Mergepace. "Refs #N" doesn't tie a task, so Mergepace can't
tell which task it is. Edit the description on GitHub: write "Fixes #N" when
the pull request finishes the task, or "Part of #N" when it does only part of
it, with N the task's number. The next check then merges it. Or merge it
yourself on GitHub.
The message goes on with a second way, for a pull request that has no task.
With [landing by label](../merge-rules.md#land-a-pull-request-without-a-task)
on, it names the label to add. With it off, it says where an admin turns it
on: **Merging**, **Who merges**, **Land pull requests that have no task**.

<a id="merge-it-on-github"></a>
**"PR #15 could be merged 1 h ago and still isn't. Mergepace doesn't merge it itself, so the agent or a person with write access has to."** (under **Needs you** on Today, fix: "Merge it on GitHub.")
The merge rules allow the pull request, but Mergepace won't merge it: no agent
took its task through Mergepace, or a person opened it without claiming its task through Mergepace, or merging is off. Open it on GitHub and merge
it. This shows after 30 minutes, also while the merges-per-hour limit holds it.

**"… Unblocks 2 more: #1159, #1161."** (under **Needs you** on Today)
Agent pull requests stacked behind each other (each changes files an older open one changes) that are all stuck show once, on the pull request that unblocks the rest, and say how many wait behind it. Fix that one and the others show again only if they are still stuck.

<a id="merge-conflict"></a>
**"PR #15 has had a merge conflict with main for 1 h."** (under **Needs you** on Today)
The pull request's branch conflicts with `main`, so it can't merge, and
GitHub runs no CI on it. Mergepace starts one builder for each new commit
to merge `main` into the branch and fix the conflicts. It shows after 30
minutes, counted from when Mergepace first saw the conflict on that commit.
That start is saved, so an update or restart doesn't begin the 30 minutes
again. When that builder came and left without a push (it couldn't take the
task, or its run ended), the fix says "No agent will be started for this
commit": merge `main` into the branch yourself, or close the pull request so its task
is handed out again.

**"#15 …: Conflicts with main."** (with the pill **Conflict**, under **Needs you** on Today)
The same for any pull request, also one a person opened. It says "Mergepace
starts an agent to fix it" only when an agent opened it, **A builder fixes
conflicts?** is set to **Yes** and a builder can start here now (nothing is paused).
Otherwise merge `main` into its branch and fix the conflict yourself.

<a id="everything-paused"></a>
**"PR #15 could be merged 1 h ago, but everything is paused, so nothing merges it."** (under **Needs you** on Today)
Someone paused everything in the repository: nothing is handed out,
started or merged until it's resumed. An admin presses **Resume** on the
repository's **Today**. While it's paused, Needs you also says the
pause is why no reviewer starts ("… no reviewer has been started for it:
everything is paused."), and the agents tile says starting agents is
paused. The same goes for a merge conflict or failing tests nobody is
fixing: while starts are paused, Needs you points to Resume, not to a
builder that won't start. When only starting agents is paused, merges go
on; an admin sets **Pause new starts only** to **No** (**Agents › Agents at once**,
under **Changed less often**). Scripts
can call `POST /api/v1/launchers/resume-all` instead.

<a id="missed-update"></a>
**"Mergepace was too busy to take an update from GitHub about this repository, so it can't be sure how many pull requests merged here in the last hour. It merges again from 15:10 UTC."**

**"Mergepace can't read right now whether an update from GitHub it was too busy to take holds merging here, so merges wait until it can."**
Mergepace counts the merges for the merges-per-hour limit from GitHub's
updates, and GitHub doesn't send one again that Mergepace turned away
because it was busy. So Mergepace holds its own and agents' merges in that
repository as if the limit were reached, and asks GitHub which pull requests
merged in the last hour. Once GitHub answers, Mergepace counts them and
merges again, usually within two minutes. If GitHub can't say, Mergepace asks
a few more times, and merges again at the time shown at the latest. Another
missed update starts this again. Nothing to do: it clears by itself, and the
fix for main still merges. The second line means Mergepace can't yet read
what it saved about this, so merges wait; it clears by itself once it can. If
it keeps happening, the server gets more updates than it can take at once;
ask whoever runs Mergepace to look at its load.

<a id="tests-running-or-failing"></a>
**"Tests running", "Tests failing", "Conflicts with main" or "Waits for: …"** (on Today, and under
**What this means for your open pull requests** on the rule lines page, under **Merging › Folders with their own rule**).
Both pages word a pull request the same way. "Tests running" means wait;
"Tests failing" means the agent fixes them on its next run, unless Mergepace
starts no builder for that pull request (a question waits for an answer, review
rounds are used up, a person must push): then the line under it says who acts
next, the same as Needs you. "Conflicts with
main" means it can't merge until `main` is merged into its branch and the
conflict is fixed; GitHub starts no pull request tests on it before that.
"Waits for: …" is an approved pull request with passing tests that Mergepace
still holds back: the words after it say what it waits for, as Needs you does.

<a id="other-app-check-hung"></a>
**"A check from <app> on PR #N has been running for … and hasn't finished; Mergepace waits for it."**
(on Today › Needs you). The pull request's own tests passed, but a check
from another app that isn't required (a website preview stuck "Building")
never finished. Mergepace waits for it: a check that hasn't finished is not
green, and nothing is loosened. Press **Run again** on the row: Mergepace
asks GitHub to run that app's check once more and the row says "Asked
<app> to run again". People with write access see the button; a second press
within a minute does nothing new, and Mergepace doesn't ask again by itself.
If GitHub answers "GitHub didn't let Mergepace run it again", the app doesn't
allow it: on GitHub, open the check from the pull request's Checks list
and run it there, or remove the app from the repository.

<a id="cant-check"></a>
**"Can't check right now"** (under **What this means for your open pull requests**).
The code host didn't answer. Mergepace tries again; the pull request is
not counted as fine until it can check.

## GitHub refuses Mergepace's check

<a id="checks-refused"></a>
**"GitHub refuses Mergepace's check"** (on Setup, and under **Merging**, where the row says "Needs fixing").
Mergepace isn't allowed to post its check on the repository's pull requests
yet, so a merge rule that needs it can't be met. Fix it in two steps:

1. Press the link on the card and accept the **Checks** permission on GitHub.
2. Back on Setup, press **I accepted it, check again**.

The check is tried on an open pull request, so one has to be open. If none
is, Setup says so; Mergepace also tries again by itself on the next pull
request.

## Access and keys

<a id="key-stopped"></a>
**An access key stops working.**
A key works until it is cancelled or ends (keys show "Key ends in N days"
from 14 days before). Make a new one under **Agents › Access keys**, then cancel the old
one: "Cancel this key" asks first, and the agent stops getting tasks at
once. It also gives back the key's claims on files, so other agents can take
them, and the page says how many.

<a id="key-no-record"></a>
**"Mergepace has no record of this access key."**
The key was made on a server that has since lost its list of keys (one
running without a database restarted), or its record is gone. Mergepace
can't tell it from a cancelled key, so it refuses it. Make a new one on the repository's **Agents** page and give it to the agent.

<a id="key-before-sign-in"></a>
**"This access key was made before sign-in was turned on."**
The key was made while the server ran without GitHub sign-in, so it names
nobody whose access could stand behind it. Now that sign-in is on, it no
longer works (the **Agents** page shows it as "Made before sign-in: make a
new one"). Make a new one on the repository's **Agents** page, give it to the
agent, then cancel the old one.

<a id="key-maker-unchecked"></a>
**"Couldn't check with GitHub whether … still has write access. Try again in a minute."**
GitHub isn't answering about the access of the person who made the key.
Calls that change anything (taking or giving back tasks, approving, a
worker waiting for its next run) need an answer from the last 5 minutes;
looking (status, claims, whether a pull request may merge) keeps working
on the last answer for up to an hour. Nothing to change: try again in a
minute (`mergepace work` does so by itself).

<a id="usage-needs-database"></a>
**"Usage needs a database. Whoever runs this server sets DATABASE_URL."**
Usage numbers need the server's database. Ask whoever runs the server.

<a id="levels-no-repos"></a>
**"Workspace and group settings need sign-in with GitHub or the GitHub App on this server, so Mergepace knows which repositories you can open."**
Without sign-in with GitHub and without the GitHub App, Mergepace can't tell
which repositories, and so which workspaces and groups, you can open, so
it can't find any of them, even when the name is right. Ask whoever runs the
server to set up sign-in with GitHub or the GitHub App
([hosting](../hosting.md)). Until then, change settings one repository at a
time, with `?repo={owner}/{name}`.

<a id="org-limits"></a>
**"acme already has 300 agent keys, the most this server allows."**
The server caps how many agent access keys one workspace can have (it
counts worker and agent keys not cancelled). Cancel keys you no longer use under **Agents › Access keys**, then make the
new one. If you need more, ask whoever runs the server: they can raise it
for your workspace ([`org_limits:`](../hosting.md)).

**"acme already has 500 repositories on this server, the most it allows."**
The server caps how many repositories one workspace can use Mergepace
on. A repository counts from the first time Mergepace serves it.
To make room, open a repository you no longer use with Mergepace, open its
**Setup** page, then **Stop using Mergepace here**, and press **Stop**, or remove the Mergepace
app from it on GitHub; then try again. If you need more, ask whoever runs
the server ([`org_limits:`](../hosting.md)).

**"Mergepace couldn't read its database to count acme's repositories just now."**
Mergepace couldn't reach its database to count the workspace's
repositories, so it doesn't start on a new one yet. Repositories it
already works on aren't affected. Try again in a minute; if it keeps
happening, tell whoever runs the server.

**"acme already has 50 launchers, the most this server allows."**
The same for launchers, across all of the workspace's repositories.
Remove launchers you no longer use under **Agents › Connections** (a row's **More**, then **Remove**), then add
the new one, or ask whoever runs the server for more.

**"acme's agents already have 1,000 worker slots waiting, the most at once."**
The server caps how many worker slots one workspace can have waiting
for work at once, across all its repositories. The worker waits a minute
and asks again by itself, so nothing is lost; to stay under it, run fewer
`mergepace work` machines (or fewer slots each), or ask whoever runs the
server for more.

**"Too many calls from acme this minute. Wait a minute, then try again."**
All of the workspace's agents and people together made as many calls
to Mergepace's API or connector this minute as the server allows. Wait a
minute (the answer's `Retry-After` says how long), then try again. If your
agents hit it often, make them ask less often, or ask whoever runs the
server for more. **Pause** still works while it shows, so you
can always stop the repository's agents.

<a id="fair-share"></a>
**"This server holds as many waiting workers as it can, and acme's agents already have their share. Ask for work every minute instead, or try again later."**
The server is full of workers waiting for work, and your workspace
already has its fair share of them. Nothing to do: the worker asks again
by itself a minute later. If it happens often, ask whoever runs the server
to run another copy.

A lowered cap never removes anything: keys and launchers you already have
keep working, and only adding more is refused until you're under it.

<a id="cli-cant-reach"></a>
**"Couldn't reach … Check the address, or that the server is running."** from `mergepace login`.
The command couldn't connect to the server. Check the address (it starts
with `https://`) and your connection, then run the command again. If the
address is right, ask whoever runs the server whether it is up.

<a id="cli-keys-not-checked"></a>
**"Couldn't check the keys. Run mergepace login again in a moment."** from `mergepace login`.
Mergepace couldn't check the new keys just then, so it cancelled this
sign-in. Nothing is wrong with your account: run `mergepace login` (or
`mergepace login --code`) again in a moment.

<a id="cli-sign-in-cancelled"></a>
**"this sign-in was cancelled"** from `mergepace login --code`.
The sign-in was approved, but its key was refused before the command got
it; the rest of the message says why (one of the three below). Run
`mergepace login --code` again.

<a id="cli-keys-cancelled"></a>
**"This sign-in's keys were cancelled after it was approved."** from `mergepace login`.
Someone cancelled the new keys on the repository's Agents page between your
approval and the command collecting them. Run `mergepace login` (or
`mergepace login --code`) again and approve once more; if they keep being
cancelled, ask your repository's admins why.

<a id="cli-repository-replaced"></a>
**"A repository picked for this sign-in was replaced by another with the same name after it was approved."** from `mergepace login`.
A repository you picked was deleted or renamed, and another now has its
name, so its keys could reach the wrong repository. Run `mergepace login`
again and pick the repositories again.

<a id="cli-keys-ran-out"></a>
**"This sign-in's keys ran out before they were collected."** from `mergepace login`.
The new keys ended before the command came to collect them. Run
`mergepace login` again and leave it running until it says you're signed
in.

<a id="cli-keys-no-longer-work"></a>
**"This sign-in's keys no longer work on this server."** from `mergepace login`.
The server changed since the keys were made, so it won't accept them. Run
`mergepace login` again and approve the new keys.

<a id="cli-no-record"></a>
**"Mergepace has no record of this sign-in's keys any more, so it can't hand them out."** from `mergepace login`.
The server has lost the record of these keys. That happens after a restored
backup, or on a server without `DATABASE_URL`, where records don't survive a
restart. Run `mergepace login` again to make new keys.

Both say "the code ran out before it was approved" on a `mergepace` CLI
from before 13 November 2026. Update the CLI to see the real reason.

## The host isn't answering

<a id="host-not-answering"></a>
**"GitHub isn't answering. Numbers are from 12:41 UTC (11 minutes ago)."** or **"GitHub isn't answering. Mergepace tries again every minute."**
Nothing is wrong on your side. Wait; the numbers update when the host
answers again. Agents keep their tasks meanwhile.

<a id="host-read-failed"></a>
**"Couldn't read the repository from GitHub just now. Try again in a minute."**
A one-off failure. Try again in a minute.

<a id="menu-out-of-date"></a>
**The menu or the Setup number on a tab looks a few minutes old.**
When GitHub is slow, pages open at once with what Mergepace last knew (your
repositories, the Setup number) and update on the next load. Reload in a
minute. A repository you can no longer open on GitHub is still refused
when you open it.

**Still stuck?** If your server shows **Report a problem** in the account menu (in the top
bar when sign-in is off), use it: it sends what you write, your login, the kind of page you were on,
the time and the version of Mergepace. If it opens a short form, say what happened and what you
expected, and press **Send**. The names on the page (the repository, the pull request) go
only if you tick the box that lists them. The answer comes back on the same page, under
**Your reports**, and Mergepace tells you in your notifications. Don't put passwords, keys
or security problems in it: report those privately as the page says. If it opens a page
with an email address, press **Copy** and write to that address, or **Open in your email
app**. If there's no such link, ask whoever runs the server.

Next: open the repository's **Report**, or read
[Concepts](concepts.md) for what each state means.

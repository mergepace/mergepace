# Notifications

Mergepace keeps a list of notifications for each person signed in with
GitHub, on the **Needs you** page. The bar at the top says how many open items
there are ("3 need you"): the same number on every page, and the same as
**Today › Needs you**. Press it to see the list; the account menu has **Needs
you** too.
A line about a launcher that stopped starting agents opens Agents at that
launcher's row.
Unread lines are marked **New**; press **Mark all read** to clear them. Opening the
list doesn't mark anything read. How you are told is set in **Settings › What reaches you**.

The page opens with one plain answer: "Nothing needs you" or "3 need you".
The number is the same list as Today › Needs you, added up over every
repository you can see. While a repository's Today list can't be worked out
just now (right after an update, or a read that was cut short), the last full
number stays, so the pages never show a shorter one. Each repository with
something for you has a row with how many, and **Open Today**, and a thing that
isn't one repository's (the code host's limit running low) has a row of its own;
the rows add up to the number at the top. Your repositories, on Home, says the
same number under **Needs you**.

**Alerts still open** lists the alerts whose cause isn't over, each with its
repository, the time, **! Needs you** and one button that opens the place
where it is dealt with, such as **Agents** or **Today**.
An alert closes by itself when its cause ends: a newer alert about the agent
starts a day replaces the older one, and "isn't deployed" closes when a deploy
is seen, or when none was seen for 7 days.

Under **More**, **Earlier, fixed** holds the lines that are dealt with (a
merge, a close or a fix), with how many there are and the first few. It is
closed until you open it. **Pull requests you follow** is there too. Both
work without script.

**Email me** is where you choose what Mergepace emails you: what needs you, a
daily digest, or nothing (the default). Type your address once and open the
link Mergepace sends to confirm it. What needs you comes a few minutes after
it comes up, the digest in your morning. Without a mail server the card says
so; see [Email](email.md).

An alert moves there by itself once its problem ends: everything runs again
after a pause, CI starts, a deploy arrives, the pull request merges or
closes, or a day has passed since the agent starts were used. While
Mergepace can't tell, the alert stays under **needs you**.

A problem that comes back is one line, not many. When tests on main fail and
then pass again, or a launcher stops and then works again, the list says
"Tests failed on main in acme/app 7 times, each fixed." A problem that is
still open shows once, with how often it failed.

Notifications need two things on the server, and nothing else to set up:

- **Sign-in with GitHub**, so Mergepace knows who each person is.
- **The database** (`DATABASE_URL`), so notifications and followed pull
  requests survive a restart and every server copy sees the same ones.

Without either, there is no count in the bar, and the Needs you page says what is
missing.

## What you get

Every notification is one sentence of at most 90 characters, with the
repository's name, and one button that says where it goes. What is behind it
(why a limit holds, what a change was) is on the page the button opens.

**Alerts about a repository.** They go to everyone with write access who
has opened that repository's pages on Mergepace in the last 30 days.
Mergepace checks your access again before each alert (through the GitHub
App, or with the server's own GitHub token where the App isn't installed),
so if you lose write access you stop getting them. You get alerts only
about what happens after you first opened the repository's pages.

- Tests are failing on main, and later "Tests pass again on main". When
  main is fixed, the failing line and the fix become one line ("Tests
  failed on main in acme/app and pass again."), so a problem that is over
  doesn't stay as new.
- Everything is paused.
- The reviewer (or builder) agent stopped starting: it says which agents
  ("The builder agent stopped starting in acme/app."), never a launcher's ID
  or address, one notification for each launcher. Why it stopped, with the
  fix, is on the Agents page it opens. When it works again, a
  second line says so. It opens the Agents page,
  where the launcher shows as **Stopped starting**, with since when and
  what to do. Once it works again, it shows as **Started again** for a day.
- Tests aren't starting, so new work is on hold.
- The newest commit on main isn't deployed an hour after its tests passed
  (only where a deploy has happened in the last 7 days). It waits while that
  commit is being deployed, for up to an hour. If your deploys start at set
  times or by hand, it comes when one fails or leaves the commit out, or after
  a day without one. This works with the
  GitHub App and with the server's own GitHub token alone.
  If `deploy.workflow` names a file the repository doesn't have, there are no
  deploy alerts, and Set up says so until the name is fixed.

**GitHub's hourly limit ran out.** Admins get one notification when it does:
"GitHub's limit ran out: stopped until 2 Jan 13:00 UTC. Most went to
dispatcher (42%)." It says what took most of the calls and when Mergepace
goes on by itself, and its button opens **Report › GitHub calls**. It comes
once each time the limit runs out, however many repositories or server
copies there are, and it is sent from what Mergepace already knows, so it
arrives while the limit is out. It reaches the admins who have opened the
repository in the last 30 days, as they last had access: Mergepace can't look
their access up while GitHub refuses its calls. The short "too many calls at
once" pause tells nobody. The line about GitHub calls running low on Needs
you stays as it is.

**Changes on pull requests you follow**: one notification for each change.
They start with what happens after you press Follow. Mergepace checks you
can still open the repository before each one, so if you lose access you
stop getting them (you can still unfollow).

- It was merged, or closed without merging.
- Someone with write access to the repository (or one of its trusted
  reviewer accounts; one that isn't a bot notifies only while it still has
  write access) asked for changes. Reviews from anyone else don't notify.
  With **Only another person** on in the merge rules, a review from someone
  who built the pull request doesn't notify either. Nor does any review
  while Mergepace doesn't yet know who built it (before its first merge
  decision, or after a restart) or can't read the repository's settings.
- Tests failed (once for each new commit, however many test runs fail). It
  can arrive up to 2 minutes after the failure: Mergepace waits until it has
  checked the commit's tests (usually within a minute, at most 2 minutes) so
  a run that is still getting its runner isn't reported as failed.
- CI didn't run: no job got a runner, so nothing was tested. Fix the runner
  or billing, then run it again. A commit whose tests never got a runner gets
  this message, not "Tests failed".
- A check from another app failed (a website preview, for example), and no
  check of the repository's own CI did. Open the pull request's Checks tab to
  see why, then fix it or run it again.
- It shows up under Stuck now (for example, it has waited too long for a
  review, or a check from another app, such as a website preview, has kept
  running for 30 minutes after the repository's own CI finished: Mergepace
  waits for it, so open the pull request's Checks tab and run it again in
  that app, or remove the check from the repository).
- It shows up under Stuck now as `task_done_elsewhere`: its task was already
  done by another pull request that merged, so it holds no files and nothing
  else will happen to it. Close it, or push again if it adds something.

An open issue that a merged pull request says it closes (`Fixes #12`), but that
GitHub left open, also shows up under Stuck now, as `issue_done_elsewhere`:
"Close #12: #30 already fixed it." Mergepace doesn't close the issue itself.
It goes away when the issue is closed, or reopened after the merge.

**Limits that hold work back** go to a repository's admins only (people
with admin access who opened its pages in the last 30 days). Mergepace only
tells you; it never raises a limit by itself.

- 80% or more of the repository's **Agent starts a day** are used (once a
  day at most).
- All of them are used, with about when the next start is allowed (once a
  day at most).
- Another limit has kept waiting work waiting for more than 30 minutes:
  **Most agents at once**, **Reviewers at once**, a launcher's hourly limit, or the code host's API
  limit. One message each time a limit starts holding work. Pauses, **Watch
  only**, failing tests on main and CI that isn't starting have their own
  alerts above.

See [Troubleshooting](guide/troubleshooting.md#a-limit-holds-work-back) for
what to do about each.

**A looser change** asks every admin of the repository except the person who
made it: you saw its "Looser:" lines when you saved it, so Mergepace keeps it
as you saved it and doesn't ask you again (any other admin is still asked).
Your own is under **Earlier, fixed**, with **Undo**, when the repository has
another admin, and always in Setup › What changed here. When a saved change lets Mergepace do more (a rule, the
mode, or a limit that allows more), each other admin sees a line such as
"octo-owner made a rule less strict in acme/app:  Agent starts a day: 200 → 1,000." It
stays at the top of the list until that admin presses **Keep it**, which
clears it for them only, or **Undo**, which opens Setup › What changed here,
where Restore asks before it changes anything. You can't turn it off, and
it doesn't depend on any other notification setting. Several looser changes
by one person to the same setting before you look show as one line, the
newest, with its before and after; another person's change to it is a line of
its own. A change that is the same or stricter sends nothing.

**Security finding notices** go to a repository's admins only, and never
carry the finding's details. They come once the security reviewer is
built.

**When Mergepace changes a setting for a suggestion**, each admin who has
looked at the repository in the last 30 days gets one notification: "Mergepace
added `go.sum` to “One pull request at a time” because Most pull requests at
once: 4." Its **Undo** button opens the Report's line for that change, where
Undo is one press for 7 days; after that the button reads **Open**. It is news, so it doesn't count as something
that needs you. The [digest](digest.md) says it too, under **Mergepace did**,
and so does the [status issue](#the-status-issue-on-github) when that is on,
for as long as Undo works. While [away mode](#while-youre-away) is on the
notification isn't sent; the digest still says it. It comes once per change,
however many Mergepace servers run. If it couldn't be sent, Mergepace sends it
on its next check of the repository, once, while Undo still works.

Notifications hold numbers and Mergepace's own words, never pull request
titles or other text people wrote.

## While you're away

A repository's admin can set **away mode**: "I'm away until" a date, at
most 60 days ahead. A later date is refused with the latest one allowed.
Any admin can set it or end it, and it ends by itself on that date. Press
**Go away** next to **Pause** on **Today** (or in **Settings**), check
the date (a week ahead to start) and press **Go away**. While it is on, every page of
the repository says "Away until Fri Dec 4. Only urgent alerts are sent.",
and an admin can press **I'm back**. Steps:
[How to go away](guide/how-to/go-away.md).

While it is on, only urgent alerts go out: tests failing on main (and
"Tests pass again on main"), CI that isn't starting, security findings,
stuck work that recovery told about (a stuck team is urgent), and
everything paused. A looser change to the settings still reaches every
admin. Everything else (changes on pull requests you follow, limits holding
work back, a launcher that stopped, a change Mergepace made for a
suggestion) isn't sent; the [digest](digest.md) still tells what happened.

Two stricter choices can go with it: **Pause new work** pauses everything
(nothing merges, starts or is handed out until an admin resumes), and
**Only people merge** sets the mode to Hand out work, where agents take
tasks and people merge. A pause away mode set itself doesn't send
"Everything is paused". Away mode never changes the merge rules, the
budgets, or the planner and ideas settings.

When away mode ends, those choices stay. Each admin gets one notification,
"Welcome back. Away mode in acme/app is over. Choose what resumes.", and
nothing gets looser until an admin changes it. It
comes once, however many Mergepace servers run, to the admins who look at
the repository within 7 days of the end. Its button, **See what gets
looser**, opens the repository's page, where the same lines wait under
"Looser:" with **Go back to before**. Only pressing it resumes new work or
lets agents merge again.

## The status issue on GitHub

Short version: [How to get told on GitHub when something needs you](guide/how-to/get-told-on-github.md).

Mergepace can also tell you on GitHub itself, without sign-in or a
database: one issue per repository, **"Mergepace: waiting for you"**, that
lists what needs a person there: pull requests waiting for people, tasks
held until someone allows them (by number, never the title), each
Set up problem, and the stalls below. Mergepace updates it when the
list changes, closes it when nothing needs you, and reopens it when
something does. GitHub notifies whoever watches the repository, as for any
issue.

It writes to your repository, so it's off until the repository turns it on.
The easy way: on the repository's **Set up** page (once setup is done, open it from the
account menu › **Set up**), under Optional, press
**Open the pull request** on "Tell me on GitHub when something needs me".
Mergepace opens a pull request that adds just these two lines to
`.mergepace.yml` and takes you to it; merge it and the row turns done. A file
that already exists keeps its comments, order and values: only the missing
lines are added, and a value you set differently (say `issue: false`) is
never changed, the page shows "Already set to false" instead. When Mergepace
can't open the pull request (it needs Contents and Pull requests set to read
and write for the GitHub App, and a file it can read), the page says why and
shows the lines to add by hand:

```yaml
alerts:
  issue: true
```

The stalls it tells you about, one line each, for as long as they last:

- `main` is broken: tests have failed for more than 30 minutes (**See what
  failed**);
- tests aren't starting on pull requests (**See why**);
- some work can't start: no working connection fits it (none set up,
  one broken or paused; **See why**);
- a pull request the rules allow but GitHub refused to merge: "#42
  couldn't merge" (**See why**);
- the limits holding work back that the repository's **Today** page shows at the top, one line per limit: the **Agent starts a day** (the last 24 hours)
  used up or mostly used, and, after 30 minutes of holding waiting work, **Most agents at
  once**, **Reviewers at once**, a launcher's hourly limit or the code
  host's request limit. **See why** on the start-budget and limit lines leads to
  **Agents**, under **How much**, where admins change the limit. A limit clears
  by itself, so its line is under "For your information", isn't counted, and
  never opens the issue on its own;
- a setting Mergepace changed by itself for a suggestion, for 7 days, while Undo works (after that the button reads **Open**): "Mergepace added `go.sum` to “One pull request at a time”
  because Most pull requests at once: 4. Undo it on the Report."
  **Open** leads to the Report's line for it. It is under "For your
  information" too.

Each line stays word for word until it clears, so the issue is written once
when it appears and once when it clears. Each line's **Open** link leads to
the repository's page on Mergepace (not to a test run, which changes with
each new failing run). The issue starts with a bold line ("**2 things need a
person.**"), and the file and setting names for engineers sit in a "For
engineers" fold at its end. The lines hold only Mergepace's own words and pull
request numbers, never the code host's answer or any text people wrote.

The 30 minutes count from when the work first started being held, as
Mergepace saved it in its database. A restart, or another server copy taking
over, doesn't start them again.

What to know:

- **Only the repository's own file counts.** Mergepace reads `alerts` from
  `.mergepace.yml` on the repository's default branch, again after each
  push to it. The server's own settings file accepts the same lines but
  never turns the status issue on for every repository. A file Mergepace
  can't read or parse counts as off.
- **It needs "Issues: read and write"** for the Mergepace GitHub App (see
  [github-app.md](github-app.md), "Optional permissions"). Without it,
  Set up shows "The status issue needs a permission" with a button to accept
  it on GitHub. With Issues turned off in the repository, Set up says to turn
  them on.
- **Refusals show on every copy:** with the database, each server copy's
  Set up shows the last refusal, and it survives a restart. Without the
  database, it shows until the server restarts.
- **What it writes:** only that one issue, opened by the Mergepace app.
  Pull requests show by number (GitHub shows their titles); nothing from
  issue or pull request text is copied in. Edits to the issue are replaced
  at the next update.
- **How often:** every repository is looked at once every 15 minutes,
  spread over that time. It writes only when the list changed. With several
  server copies, one at a time keeps the issues.
- **To stop:** remove `alerts` from `.mergepace.yml` (or set
  `issue: false`). At its next look (within 15 minutes), Mergepace closes
  its issue once, with a line saying why, and writes nothing more while it
  stays off. If Mergepace can't read or understand the file, it changes
  nothing.

## New cases, for the server's operators

If you run this server (your login is in `MERGEPACE_SERVER_ADMINS`) and
you have signed in, a new case that needs a person ("A new case needs
you.") is one notification for you, and its button opens the case. Nobody
else gets it, and it names no repository. When 5 or more cases open
within a minute, you get one "5 new cases need you." that opens the list.
The email follows your own choice under Email me, like any other
notification.

Where the server takes a set number of new workspaces a day, you also get one
notification a day once they are all in ("Today's 10 new workspaces are in.
Anyone else is turned away until tomorrow."). Its button opens the list of
workspaces.

Work stuck in a workspace opens a case without a notification: look at
the Cases list, or at the number beside **Cases** in the top bar. Both
leave out stuck work in a workspace you run yourself (you're an admin of
one of its repositories), because its Today page shows it.

## Follow a pull request

Following replaces "check this pull request again in 20 minutes" runs.

- **On the pages:** open the page of a task with a pull request (from
  **Today** or **Work**) and press **Follow**. Press **Following ✓** to stop.
- **From your agent's session:** ask your agent to follow the pull
  request, with the repository and its number. It works only from a
  person's own session: runs that Mergepace started are refused. (The
  agent uses the `follow_pr` tool: see
  [Agent tools and API](guide/reference/agent-tools-and-api.md).)

A follow ends by itself when the pull request merges or closes, or after 7
days. To keep going for another 7 days, press **Following ✓**, then
**Follow** again. You can follow up to 50
pull requests at once; unfollow one on the Needs you page to make room.

## Limits

- Up to 500 notifications per person, the newest; each kept for 30 days.
- Up to 50 followed pull requests per person, each for up to 7 days.
- The same change is kept once per person, even when it reaches more than
  one server copy or comes again after a restart.

## API

`GET /api/v1/notifications` answers your newest notifications as JSON, for
the repositories of the key you call with. Use the key `mergepace login`
saved for you (it covers the repositories you picked), or an access key you
made for one repository while signed in with GitHub. The server-wide access key, a
repository's own keys (they belong to the repository, not to you) and
agents' start keys are refused.

- `?limit=N`: how many, from 1 to 500 (default 100).

```json
{"notifications": [
  {"id": 12, "repo": "acme/app", "pr": 42, "kind": "ci_red",
   "text": "Tests failed on #42.", "link": "https://github.com/acme/app/pull/42",
   "at": "2026-11-08T12:00:00Z", "new": true}
]}
```

`kind` is one of `pr_merged`, `pr_closed`, `changes_asked`, `ci_red`,
`stuck`, `ci_not_run`, `other_check_failed`, `main_red`, `paused_everything`,
`main_green`, `launcher_broken`, `launcher_fixed`, `ci_not_started`, `agent_merged_in_hand_out`,
`budget_near`, `budget_used_up`, `limit_held` and `security_finding`.

`budget_near`, `budget_used_up` and `limit_held` go to the repository's
admins: most or all of the agent starts a day (the last 24 hours) are used, or another limit has
held waiting work for more than 30 minutes. Their **Open** link leads to
**Agents**, under **How much**, where admins change the limits. The
repository's **Today** page shows the same at the top, with **Change it** for
admins where the limit is a number that can still go higher ([what to do](guide/troubleshooting.md#a-limit-holds-work-back)).

`ci_not_run` is sent for a followed pull request when no job of its CI got a
runner, so nothing was tested: fix the runner or billing, then run it again.

`other_check_failed` is sent for a followed pull request when only checks from
other apps that aren't required failed (a website preview, for example): no
agent is started, so open the pull request's Checks tab to see why, then fix
it or run it again.

The [daily digest](digest.md) is something else: once a day, a repository's
merges, what needs people, what is stuck and its tasks ready, sent to an address
the repository's admin gives under **Settings › What reaches you**, and shown on the repository's
digest page. It is for the repository, not for one person, so it doesn't
carry your notifications.

## How it works

Every 30 seconds, each server copy reads the new events it recorded for the
repositories someone follows or watches, and every 2 minutes the Stuck now
items of the repositories with followed pull requests and the limits that
held work back in each watched repository's last dispatcher run. Each becomes a
notification for the people it's for. Events from before a restart aren't
notified again, and nobody gets a change that happened before they followed
the pull request or first opened the repository. Old notifications, ended follows and views older than 30
days are deleted about once an hour.

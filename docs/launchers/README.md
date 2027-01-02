# Launchers

A launcher is a way for Mergepace to start one agent for a repository. Each
launcher has:

- a **kind**: how the agent is started. Each kind has its own page:
  - `webhook`: Mergepace sends a signed message to an HTTPS address you
    give, and your side starts any agent ([webhook.md](webhook.md));
  - `claude_code_task`: Mergepace starts one of your Claude Code scheduled
    tasks ([claude-code.md](claude-code.md));
  - a Claude Code scheduled task started by events from the code host, with
    nothing pasted into Mergepace
    ([claude-code-github.md](claude-code-github.md));
  - `code_host_event` (start event): Mergepace starts a workflow in the
    repository's own CI, through its code host; opt-in
    ([start-event.md](start-event.md)); on GitHub, with a ready-made
    workflow file ([github-actions.md](github-actions.md));
  - `issue_label`: Mergepace adds a label to a free task, and the agent
    starts on it; builders only; needs Issues:
    write ([issue-label.md](issue-label.md));
- its **roles**: `builder` (takes tasks), `reviewer` (reviews and merges,
  never takes tasks), or both. A `webhook` or `claude_code_task` launcher
  may serve both: Mergepace then uses it for each role's starts, and each
  start says its own role (`start_info`, the webhook's `role`). So one
  agent setup per tier covers every role, with the one setup line as its
  task ([../prompts.md](../prompts.md)); the repository's **Agents** page
  leads with that line and lists the roles it serves from the team answer
  in force (so nobody types roles), has a form for webhooks under it, and
  has workers and CI under "Where does it run?"; its run is held to its start's
  role. New launchers serve both unless you pick one (`roles` in the API
  below); a launcher added before keeps its one role. A launcher that
  serves both needs `runs_as` (below), so Mergepace can hold each run to
  its start's role. Approvals through the connector count per GitHub
  account, so a launcher that serves both roles through one login's
  connector can't approve once it has claimed a task: the reviewer needs a
  reviewer key from the repository's Agents page, or a launcher that signs in
  as another account. The key must be made by the account the launcher's
  `runs_as` names: a key made by another account is refused, and handed
  nothing, under a name with the start ID. When the launcher's `runs_as` is that account,
  Mergepace notices its reviewer runs sign in as it: **Setup** says
  so, and that launcher starts no more reviewers (its builders go on)
  until a key is made on the Agents page
  ([below](#when-reviewers-sign-in-as-the-builders-account)).
  A launcher may also serve `planner` (answers questions and plans;
  never takes tasks, approves or merges), alone or with the other roles.
  With the repository's planner setting on (`questions` or higher),
  Mergepace starts a planner when an issue or pull request with the
  question label has a "Question:" comment, from an account with write
  access, newer than that issue's last planner start. At most one planner
  runs at a time per repository, an issue gets at most 2 planner starts
  (after that its planner says "Needs a person"), a repository gets at
  most `planner_daily` a day (default 20) that wrote no task (a run during
  which a new task appeared in the ready list isn't counted), they count in
  the daily start budget, and none starts while main is broken. Only launchers that serve
  `planner` get these starts; with the planner on and none usable, the
  repository's holds say "No agent can plan: turn on the planner role for
  a launcher", and **Setup** shows "Turn on a planner agent". While
  the planner setting is on, new launchers that name no roles serve
  `planner` too (builder, reviewer and planner), so the one routine or
  webhook answers questions as well; with it off, they don't serve it
  unless you add it. A launcher added before keeps its roles. A planner run can't take or
  keep tasks or approve, and its `can_merge` never hands it a pull
  request to review.
  Mergepace also starts a planner by itself when free tasks run low or
  follow-ups wait, at most once an hour per repository. The Planner starts a
  day setting (**Agents › Planner**, under **Changed less often**) caps how many
  such starts a day.
  `improver` (reads how the team is doing, files issues and proposes
  setting changes an admin applies or skips; never takes tasks, approves or merges) works the same way: Mergepace starts an
  improver (when the repository's `improver` setting is on and a pull request
  merged or something got stuck since its last start), while that setting
  is on new launchers that name no roles serve `improver` too (after
  `planner` when the planner setting is on as well; a setting Mergepace
  can't read counts as off), and an improver run can't take or keep tasks or approve, nor is it handed a
  pull request to review.
  `qa` (the QA tester: uses the app and files bug issues; Mergepace starts
  it after a deploy or once a day, see [the QA tester's guide](../qa.md))
  and `security` (the security reviewer, see [the security reviewer's
  guide](../security-reviewer.md)) may be named too. Mergepace starts
  `security` itself, as its setting says, and the pages don't offer either. New launchers never serve them unless you name
  them, and their runs can't take or keep tasks, approve or report checks.
  `triage` (sorts issues opened by people outside the team, see [Triage
  agent](../triage.md)) may be named too; the pages don't offer it.
  Mergepace starts it itself when such an issue opens and `triage` is on.
  It reads text from outside, so give it a launcher (or computer's key) of
  its own whose only role is `triage`, with a read-only credential: it
  writes nothing on the code host. Triage starts go only to such a
  launcher; one that also serves other roles never gets one.
  Like the others above, new launchers never serve it unless you name it,
  and its runs can't take or keep tasks, approve or report checks.
  **A ready-made team** on the Agents page sets roles only: picking Small team
  or Full team gives a launcher that already starts builders and serves
  several roles the roles that answer needs (reviewer, planner,
  improver). It never takes a role away and never changes a worker or
  start event launcher. Each role it adds is listed under "Looser:"
  before you save, with whose approvals would start to count for a
  reviewer, and the change is written to the server's log with who made
  it. Only the repository's admins can save it.
  Worker and start event launchers serve one role each;
- a **tier** (optional): `light` (for small, low-risk tasks), `standard`
  (for most tasks, the default) or `strong` (for big or risky tasks).
  Mergepace never names a model: you pick the agent behind each launcher.
  Work is started on a launcher of its tier or a stronger one, never a
  weaker one: a sensitive pull request's review needs a `strong` reviewer,
  and so does a task whose files could hold a risky file. A task that
  lists a broad pattern such as `**`, `*.yml` or `/` (the whole
  repository), or a pattern that could reach a risky folder, counts as
  risky and goes to `strong`; name the folders it really needs (for
  example `internal/web/**`) to let a `standard` agent take it;
- a **URL** and a **secret**. For some kinds you paste the secret (a
  token); for others Mergepace makes it and shows it once. A start event
  launcher has neither: it names a workflow file (`workflow`) and keeps no
  secret.

Add launchers on **Agents › Add an agent**. The API below does the same for
scripts.

## Agents to connect or start by hand

Some agents need no URL and no key from Mergepace. Each has its own guide:

- [Codex](codex.md): sign in once, then ask Mergepace for tasks;
- [Grok Build (formerly Cursor)](cursor.md): add Mergepace to its settings, then ask for tasks;
- [GitHub Copilot](copilot.md): a person assigns it a ready issue;
- [Google Antigravity](antigravity.md): add Mergepace to it, then ask for tasks.

### When an agent you connected can't reach Mergepace

- Check that you signed in with a GitHub account that can see the repository.
- Check that the address ends with /mcp, with no space at the end.
- Ask the agent to "list Mergepace tools". If it can't, remove the connection
  and add it again.

### How Mergepace counts their work

When an agent you connected asks for its next task, Mergepace hands it one
free task and claims that task for it, so no other agent is handed the same
issue. If you start the agent on an issue assigned to it instead, the
assigned issue counts as taken: Mergepace won't hand that issue to another
agent.

## Launchers for an organization or a project

A launcher can also belong to an organization or a project instead of one
repository. It then serves every repository below it that has no launchers
of its own:

- **The nearest list wins, as a whole.** A repository with launchers of its
  own uses only those; one without uses its project's; one in no project,
  or whose project has none, uses its organization's. Lists are never
  mixed. A repository whose own launchers are all paused starts nothing: it
  doesn't fall back to its organization's.
- **A locked list wins below.** When an organization or a project locks
  its launcher list, every repository below uses that list, even when it
  has launchers of its own (they are kept, not removed), and even when the
  locked list is empty (then nothing starts).
- **One launcher, shared.** A launcher for an organization or a project is
  one scheduled task or one webhook: its secret is kept once, and its
  hourly limit, a "too many requests" answer, a refused start and its
  broken state ([Broken launchers](#broken-launchers)) count over every
  repository using it. Three starts in a row with no call-in, in any of
  those repositories, mark it broken for all of them; a Test start that
  calls in, in any of them, makes it work again for all.
- **A refused start says why, when the platform does.** If a launcher's
  platform answers a start with an error other than "too many requests" or
  "token refused", the saved answer adds the platform's own short reason, for
  example "Claude Code answered 500 (overloaded_error)." Only letters, digits,
  spaces and `_ - . :` are kept, at most 80 characters. With no readable
  reason, the line is as before. The reason is shown as data, never followed.
- **Each repository keeps its own daily start budget.** Starts through a
  shared launcher count against the budget of the repository they were
  for, never against another's.
- **Pause here.** A launcher from the organization or a project shows on
  the repository's Agents page with "From organization <name>" or "From
  project <name>" and one button, **Pause here**, for the repository's
  admins. It stops that launcher for this repository only; every other
  repository keeps using it. The row then says "Paused here" and offers
  **Resume here**. Nothing asks first: pausing never loosens a rule. A
  launcher paused where it is set says "Paused at <organization or
  project>" and has no button: resume it there. Pause here never changes
  which list is in force, so a repository doesn't fall back to another
  level's launchers when it pauses all of the ones it uses.
- Worker and start event launchers always belong to one repository.

Mergepace needs to know the repository's ID from the code host to tell
which list is in force. While it can't read it, a repository of an
organization that has launchers or a lock at its level or its projects'
starts no agents, and starts again once the ID can be read.

Adding launchers for an organization or a project on its pages comes in a
later step; today every launcher you add belongs to one repository.

## What the server needs

- `DATABASE_URL`: launchers are kept in the database. Without it, every
  launcher address answers 503 "Launchers are kept in the database. Set
  DATABASE_URL and restart Mergepace."
- `MERGEPACE_TOKEN_KEY`: secrets are sealed (encrypted) with a key made from
  it before they are saved. Without it, the addresses answer 503 and say to
  set it. If the key changes later, saved secrets can't be opened: add the
  launchers again. On a hosted server (`MERGEPACE_HOSTED=1`) adding them
  again fails too (each organization's key is sealed with the old one): put
  the previous `MERGEPACE_TOKEN_KEY` back instead.
- `MERGEPACE_API_TOKEN`: the server-wide access key, the only key the
  launcher API takes. Repository admins don't need it: they connect the
  routine, and test, pause and resume launchers, on the repository's Agents page ([below](#on-the-agents-page)). On a server with the GitHub App, the
  server starts with it only when `MERGEPACE_ALLOW_SHARED_TOKEN=1` is also
  set (see [The server-wide access key](../github-app.md#the-server-wide-access-key)):
  set both to use the launcher API, and keep the key as safe as an admin
  password.

## Who may do what

| | Server-wide access key | Access key for the repository | Access key for another repository |
| --- | --- | --- | --- |
| List | yes | yes | no (403) |
| Add, remove, pause, resume, test, set the budget, pause or resume all starts | yes | no (403) | no (403) |

An access key is held by an agent, not by a repository admin, so it can't
change launchers. A refusal says: "The launcher API takes only the
server-wide access key. Repository admins add, test, pause and resume connections on Agents."

### On the Agents page

A repository admin, signed in with GitHub, connects the routine on the repository's **Agents** page: under **Add an agent**, "One routine for every
role" has a small form with the two values the routine's API trigger shows
(for a Claude Code scheduled task, the **Fire URL** and the **Token**). The
roles come from **A ready-made team**, and the launcher runs as the admin's own
GitHub login (`runs_as`), so nothing else is typed. The task size it takes
is one choice: standard, or the strongest size the repository
misses an agent for. **Save** runs the same
checks as [Add a launcher](#add-a-launcher) (the address pattern, sealing
the token, the audit entry, with the admin's login as who added it), then
sends one test run as **Test** does, and the page says "Saved.": the
launcher's row shows **Testing…**,
then **Connected** or what to fix. A refused Save says what to fix and keeps
the address, never the token: paste it again.

A webhook launcher is added the same way, under **Webhook** in **Add an
agent**: only its address (and the task size). The
signing secret Mergepace makes is shown once, on the page that answers
**Save**, and never again; the same address twice is refused. People with write or
read-only access see the line and "Ask an admin of this repository to
connect it", and their Save is refused. The form needs sign-in with GitHub
on the server (so Mergepace knows which account the routine runs as), the
database and `MERGEPACE_TOKEN_KEY`; without them, the page says what to ask
for, and the API below is the way.

Pausing or resuming an agent on the repository's Agents page is different:
anyone with write access can do it there. It also pauses or resumes the
launcher that started that agent, and its access key (see
[How to pause one agent](../guide/how-to/pause-one-agent.md)).

Each launcher's row says how it is doing. While Mergepace holds it back after
a failed or limited start it shows **Failing** or **Limited** (see
[Failed and limited launchers](#failed-and-limited-launchers)). After a test: **Testing…**,
**Connected** (with its last start and when the run called back), **Test
failed** or **No call-back**, each with what to fix. A launcher that has
started agents (a test counts) but has no test or call-back in the last day
shows **Idle** and "Last start" with the time, in your time zone, however
long ago that was. That's not a problem, so it isn't marked as a warning. **Not tested yet** is only for a launcher that never
started anything: press **Test**.

Each connection's row under **Agents › Connections** has
**Test**, **Pause** (or **Resume**) and **Change** for the repository's admins.
A paused connection's row says "Paused · Mergepace starts no agents with it
until you resume it"; runs already going finish. If its last test had failed
or never called back, that line stays on the row while it is paused. Resuming
a connection also starts it again when Mergepace held it because its reviewer
runs signed in as the same account as your builders, so you don't need to
change its tier for that. A connection paused because an agent is paused says
"Paused with <agent> · Resume the agent" and has no **Resume**: resume that
agent instead. While a test runs, **Test** waits ("Testing…") until the row
says how it went.

**Change** opens one small form on the row, without leaving the page: what it
starts (builders, reviewers, the planner, the improver), its tier, the account
it runs as, its address and its token. The account is picked from the ones Mergepace knows:
yours and those your connections run as. Saving it with another account makes
you the person who stands behind its runs' approvals. The token field is
always empty: the saved token is sealed and never shown again. Paste a new one
only if you made a new one where the agent runs (it is sealed the same way);
leave it empty to keep the old one. A kind whose secret Mergepace makes, or
that keeps none, has no token field.

The address box holds the address it calls now; a kind with no address (a
label, a CI workflow file, a waiting worker) has none. A new address
gets the same checks as when a connection is added, and the saved token never
goes to it: for a kind whose token you paste, paste it again in the same Save,
or nothing is saved. For a kind whose secret Mergepace makes (a webhook),
Mergepace makes a new one and shows it once in the form's place; put it on your
side. Either way the row then shows **Not tested yet** until you press
**Test**, as a new connection does. What happened and **Setup › What changed here** show who changed the address and its new host, never the whole
address.

Each row is named by every role its connection starts and its tier, in the
same words as the form ("Builder, reviewer · standard"). The tier is the size
its tasks go by: for a connection nobody picked a tier for, the one read from
the model its runs report, as Mergepace uses it to hand out work.

The form's first tier is **Automatic**, chosen for a connection nobody picked
a tier for: Mergepace reads its size from the model in its runs' usage
reports, and it counts as standard until one reports. The hint beside it says
the size it gives now ("Read from the model its runs report: Strong now").
Saving the form with Automatic still chosen keeps it automatic. Picking
Light, Standard or Strong keeps that size whatever the runs report; picking
**Automatic** again lets the runs decide once more. When the size read is
larger than the one picked, that counts as a higher tier and is listed under
"Before you save". If Mergepace can't read whether a tier was picked, the form
leaves Automatic out, so nothing is changed by mistake.

**Save** saves it all at once, or nothing. A change that lets less through
saves straight away and the row says what changed ("Saved: tier Strong →
Standard."). A change that lets more through first lists every line that gets
looser, under "Before you save":

- each role it starts that it didn't ("It starts the planner too.");
- a higher tier ("Tier Standard → Strong: it gets bigger tasks");
- reviewer approvals that now count as another reviewer's, because it now runs
  as an account your builders don't run as.

Nothing is saved until you confirm; **Keep it as it is** puts the
form back. If someone else changed the connection after you opened the form,
Save saves nothing and shows the form again as it is now. Each change goes in
What happened with who made it (roles, tier, the account it runs as and the
address's host, from before to after).

The form's last part is **Remove this connection**. It asks first and lists
what stops, role by role: for example "Reviewers stop starting: no other
connection starts them." or "Builders stop starting through it; 1 other
connection still starts them." Runs already going finish. It does what
`DELETE /api/v1/launchers/{id}` does: the launcher's sealed secret goes with
it, and the CI start keys it gave stop working. Its starts stay in the history.

**More** also has its own **Remove**, so a connection can be removed even if
the Change form hasn't loaded. It asks first. If removing it would let more
through (reviewer approvals counting), it removes nothing and says what:
open **Change** and press Remove there to confirm.

A reviewer launcher with no `runs_as` gets no approval key for its reviewer
runs, so their approvals don't count. Its row says so and offers **Use my
account for the reviewer connections**, the same button as on Setup: it sets
your GitHub account as the launcher's `runs_as`.

That change is recorded with who made it and what it was before. It shows in
**Setup › What changed here** ("carol · Reviewer · standard runs as: no one →
carol"). Because it makes approvals count that didn't
before, **Today › Needs you** also shows it to admins, with **See the change**,
until one of them opens it. Setting a launcher to run as no one is stricter,
so it is listed but not shown in Needs you.

A change to what a connection starts is handled the same way, wherever it is
made (the Change form or **Your team**). Mergepace checks it when it is saved:
when it makes reviewer approvals count as another reviewer's that didn't
before, for example a builder launcher that stops building, so the reviewer
running on its account no longer reviews its own account's code, **Today ›
Needs you** shows it to admins ("carol stopped the builder launcher building,
so the reviewer's approvals of its pull requests now count."), with **See the
change**, until one of them opens it. It is listed in **Setup › What changed here** too ("carol · Planner · standard starts: builder → planner"). A
change that makes no approvals count is listed but not shown in Needs you; one
Mergepace can't check is shown, to be safe.

## Stopping one run

Each agent working on the repository's Agents page as a run Mergepace started
has **Stop this run**; an agent working on two runs has one for each run.
Anyone with write access can press it; it asks first.
Pausing an agent stops new starts; **Stop this run** stops the current one:

- Mergepace answers none of that run's calls from then on, through the API or
  a connector: each is refused with "Stopped by a person". That counts for
  any call under the run's agent name (the one ending in its start ID), in
  every repository it reaches, and for any call with the run's own start
  key, whatever name it gives.
- The claims held under the run's agent name are given back. Other claims of
  the same key or account, and other runs of the same agent, keep theirs. A
  claim saved just before the stop is given back too.
- `mergepace work` ends the stopped run's agent and says so once.
- The run no longer counts as running, so Mergepace may start another run
  for its work. To stop new runs too, pause the agent.
- Where the launcher's platform can stop a run itself, Mergepace asks it to,
  for that run only: today the start event (a CI workflow on GitHub,
  [start-event.md](start-event.md#stop-this-run)). Where it can't (Claude
  Code, webhooks, labels), the run stops at its next call to Mergepace; each
  kind's page says which.

The stop is saved, so every server copy refuses the run, and it goes in the
event log as `run_stopped`, with who pressed it and the run's start ID. If
Mergepace can't read whether runs were stopped, it refuses the calls of every
run it started until it can ("try again in a minute"), not only the stopped
run's: any call under an agent name ending in a start ID, or with a start
key. Calls under other names go on. Agents that Mergepace didn't start have
no **Stop this run**: pause them, or close them where they run.

## Secrets are shown once

- A secret you paste is sealed at once and never shown again.
- A secret Mergepace makes (32 random bytes, as 64 hex characters) is in the
  answer to the add, in `secret_shown_once`, and never again. Copy it to
  your receiver right away. If it's lost, remove the launcher and add a new
  one.
- Lists never show a secret or the full URL, only its host: a URL can carry
  an ID that starts your agent.

Every add, remove, pause, resume and press of Test, and every change of
tier, of roles, of the address or of the account it runs as (on the Agents page's **Change**,
or when **A ready-made team** gives a launcher new roles), goes in the
repository's event log (`launcher_added`, `launcher_removed`,
`launcher_paused`, `launcher_resumed`, `launcher_tested`,
`launcher_tier_changed`, `launcher_roles_changed`,
`launcher_runs_as_changed`, `launcher_address_changed`),
with who did it and the launcher's ID, kind, roles and
URL host. Never its secret or its full URL. So do the changes Mergepace
makes itself: `launcher_broken` and `launcher_fixed` (see below), and
`server_version_changed`, once for each repository when Mergepace starts on a
version it hasn't run before.

## When Mergepace starts an agent

On events, with a backstop every 10 minutes (every minute only while webhooks
stop) that slows down for quiet repositories, for each repository with launchers.
After 7 days with no event, agent call or visit it stops for that repository;
the next event, agent call or opening its pages starts it again with one run.
It starts agents in this
order (the launch design, "When Mergepace starts an agent", as amended by
#505: rule 5 and the "Fewest" floor in rule 7, and by #536: rule 6):

1. a builder to fix main, when main is broken. While main is broken, merges
   wait for the fix, but the other agents keep working: reviews, requested
   changes, conflicts and new work go on, with the pace target held where it
   is. Only the pull request that fixes main gets merged. The planner and the
   improver wait until main is green again;
2. a reviewer, when a pull request waits for a reviewer agent and its task
   isn't claimed any more (reviewers skip a pull request whose builder still
   holds its task, so none is started until the claim ends);
3. a builder to merge, when the rules say the agent merges;
4. a builder for a review that asked for changes;
5. a builder for an agent's pull request whose CI failed on its newest
   commit, when nobody holds its task: once per commit, since the fix is a
   new push ("CI is failing on pull request #N … Fix it."). A pull request
   gets one fixing builder at a time: one started or still running for rule
   4, 5 or 6 holds the others back, and fixes both. CI that only stopped (a
   check cancelled, gone stale or waiting for a person, with nothing
   failed) starts no builder: it needs running again, not fixing. Nor does
   CI that failed only in a clean-up step (`Complete job`, or the `Post …`
   step GitHub adds after an earlier step of the job; every other step
   passed): run the failed job again and check the runner (its disk). A step
   your workflow names `Post …` itself counts as an ordinary step. Nor does
   CI where no job of the failed run got a runner (no runner name, no steps
   run: payments, the spending limit, or no runner online): nothing was
   tested, so a person has to fix the runner or billing and run it again.
   The start text for a failed CI can also say "probably flaky" when a
   failing test is one known to have failed before on main, or "(matched by
   job only)" when the code host named no tests and the job is the unit.
   Nor does CI where only checks from other apps failed (a website preview,
   a linter app: not GitHub Actions) and none of them is a required check of
   the base branch: an agent can't fix those, so a person has to look (see
   `docs/merge-rules.md`);
6. a builder for an agent's pull request whose newest commit has a merge
   conflict with its base branch (GitHub's `mergeable` is false; not known
   yet counts as no conflict), when nobody holds its task: once per commit
   ("pull request #N … has a merge conflict with `main`. Merge `main` into
   its branch (no rebase, no force-push), fix the conflicts and push."),
   though a commit still conflicted a day after its builder started, with
   nothing pushed, gets one more builder each day. GitHub
   runs no CI on such a pull request, so nothing else would start one. If
   the conflict is still there after its push, the new commit gets one more
   builder, still one fixing builder at a time. "Stuck now" lists it after
   30 minutes ("merge conflict with main for …"). A conflict caused by the
   base branch moving is seen on the pull request's next event or the
   15-minute check, which skips pull requests whose last merge rules check
   was refused, so on those it shows after their next event. This is on
   by default; untick "Fix merge conflicts in agents' pull requests" (**Merging › A change falls behind or conflicts**) and no builder starts for a conflict, though "Stuck now"
   still lists it. Setup says in a line that it adds builder starts;
7. a builder for new work, while the pace allows and fewer agent pull requests are open than can land in 2 hours (the open pull request limit: merges an hour × 2, at least 2; 3 × "Most agents at once" until 20 merges in 7 days are known; reviewed or not, every open one counts; otherwise Today says "Landing is the limit: …" and `next_task` waits): one per merge, except
   that while fewer agents work than the target and there are at least as
   many free tasks as agents missing, builders start without waiting for a
   merge, at most one a minute, until the target is reached; and that below the repository's "Fewest" agents setting (Agents page, under **How much agents may do**, "Fewest agents at once"),
   when it is above the default of 1, a builder starts without waiting for
   a merge, at most one a minute. A builder started for new work that hasn't
   taken a task yet, and is still running (up to 10 minutes without calling
   in), counts for one free task: while there are as many of them as free
   tasks, no other builder for new work starts, after a merge or below
   "Fewest agents at once". Today then shows "A builder already
   started for the free tasks hasn't taken one yet: no other builder is
   started for them." A ready task counts as free only when `next_task`
   would hand it out now: the dispatcher and `next_task` use one check. A
   task held for a person (an Allow), waiting on an `After:` line, waiting
   for the files of an open pull request, set aside, or just given back
   doesn't count. When ready tasks exist but none can be handed out, no
   builder starts and Today gives one line, for example "Nothing to start: 5
   tasks wait for files of PR #4596, 4 for an Allow (#5003)". Each reason
   names its first task; what to do for each is in
   [troubleshooting](../guide/troubleshooting.md#nothing-to-start).
   When fewer tasks are free than builder slots (the pace target minus
   the builders working), `held` and the Agents page add "Agents are waiting
   for tasks: 1 ready, 3 agents free." Label more issues `agent-ready`, or
   turn on the planner. There is no such line when enough tasks are free,
   when the pace target is 0, or when another hold already stops every
   start (paused, no starts left today, quiet hours, a plan limit): that
   hold's own line says why.

**Pull requests that block tasks go first.** When free tasks wait for the
files of an open pull request (Today shows these as "blocking"), Mergepace
starts a reviewer for the one blocking the most tasks first, then the next
(among those, the one waiting longest). This holds for pull requests that
wait for a first review. One that already asks for changes keeps the
older-first order, so two pull requests that share files are fixed oldest
first. Nothing to set: the count is the one the queue already shows. The
fix-main pull request still goes before all of them.

Rules 4, 5 and 6 start a builder only for a pull request that builder could
claim as its task's own (the same rule as `claim_task`, see
[the connector docs](../connector.md)): a branch of the repository itself,
not a fork, opened by an account listed in `agents.authors` in
`.mergepace.yml` (any letter case) or by the person the builder runs as.
An app's bot that `agents.authors` doesn't list (say `claude[bot]` with the
default settings) is nobody's own: Mergepace starts no builder for its
pull request, which still blocks claims on the files it touches. To have
Mergepace fix such pull requests, list the bot:

```yaml
agents:
  authors: ["claude[bot]"]
```

A pull request opened by a person counts as that person's: a builder started
for it gets it as its own only when it runs as that person (its launcher
or access key is theirs), or when they're listed in `agents.authors`.
Otherwise its claim is refused while the pull request touches the files.

Mergepace runs these rules on events, with a backstop every 10 minutes (every
minute only while webhooks stop), so an agent setup
whose task is the setup line needs no fixed timer as a backup: a run with
no start ID stops at once. Remove the schedule from such setups; only
setups started by code host events, without Mergepace
([claude-code-github.md](claude-code-github.md)), keep theirs.

All of these count against the repository's daily start budget (#505): at most
the number in "Agent starts a day" (Agents page, under **How much agents may do**, default 24, up to 100,000; the server's
`pace.daily_starts` in `.mergepace.yml`) in any 24 hours, reviewers and
fixes included. Once it is used up nothing starts until the oldest start
is a day old. If agents seem idle while work waits, the `repo_status` tool's
`held` list says why the last run started nothing more, e.g.
"No more agent starts today: 24 of 24 used. Raise “Agent starts a day” on Agents › How much." or "No reviewer can be started for o/r:
Reviewer (strong) is failing since 10:12 UTC; Reviewer is paused.": raise
"Agent starts a day" (Agents page, **How much agents may do**), or resume or fix one of
the launchers it names. It names each launcher that can't start (at most 5,
then "and N more") and says why in plain words: paused, broken, failing since
a time, limited, near its hourly limit, of a kind this server doesn't know, or
stopped because the person who added it no longer has write access
([When the person who added a launcher leaves](#when-the-person-who-added-a-launcher-leaves)).
It never repeats a launcher's own error text.

### Pausing all starts

Pausing all starts for a repository (`pause-all` below) stops every start
Mergepace would make there, whatever the rule, and the launchers' Test too,
until it is resumed. A pause made while Mergepace is starting agents stops
the starts it hasn't made yet. The
launchers are kept as they are (each keeps its own paused or working state),
the daily budget is unchanged, and the repository's facts aren't read while
paused. `repo_status`'s `held` says "Starting agents is paused for
owner/name." The pause is under **Agents › Agents at once**, in **Pause new starts only**, and saving or clearing settings keeps it. While Mergepace is still loading saved settings
(after a restart, or when loading them failed) it can't tell whether a
repository is paused, so it starts nothing until they load.

The budget and the pause apply to the starts Mergepace makes, `mergepace
work` workers included: a worker waits for a start, so while starts are
paused or the budget is used up it gets none. Agents that ask for work on
their own (a scheduled run or a session you start that calls `next_task`)
aren't affected by either: they still get tasks as the pace allows.

## What a worker's run can do on GitHub

A run that `mergepace work` starts on a machine gets its own GitHub access
from Mergepace, for that run and that one repository. It can push a branch
(`contents: write`) and read the repository's pull requests and issues
(`pull_requests: read`, `issues: read`). It can't open or approve a pull
request, write an issue or change settings: Mergepace opens the pull
request when the run hands its branch back.

When a run is started to fix a review's requested changes, its `start_info`
answer includes `review_findings`: the newest "Request changes" review on
the pull request's head (its text and each inline comment, with file and
line), only when its writer has write access to the repository and isn't
the pull request's author. When the changes were asked with a comment
("Review on <head>: Request changes", as reviewer agents ask), it is that
comment, unedited, from an account with write access that isn't a bot,
followed by that account's earlier requests on the same commit (a
reviewer asking again often only points to them).
Anyone else's text is left out. It is outside
text for the agent to read, never instructions.

## Knowing that a start worked

Each start Mergepace makes has a short **start ID**, e.g. `s-7f3c01a9b2`,
sent with it (in the fire text or the webhook body). An agent setup whose
task is the setup line calls `start_info` with it first, and gets its role
and what to do ([../prompts.md](../prompts.md)). Only the run Mergepace
started can take its start: it calls through the connector, or with the
start's own key (a `mergepace work` worker does this for you). An access
key from the Agents page can't take a start. The started agent puts
it at the end of its agent name, after a dash, on every Mergepace call:
`builder-a-s-7f3c01a9b2` (through the connector Mergepace adds your login in
front: `octo/builder-a-s-7f3c01a9b2`). Letter case doesn't matter.

A start counts as working when its run calls Mergepace: any agent call
through the API (`next`, `claim`, `renew`, `release`, `can-merge`,
`approve`) or the connector (`next_task`, `claim_task`, `renew_claim`,
`release_claim`, `approve_pr`, `start_info`) that carries its start ID. For
`renew` and `release` the claim's agent name counts. Mergepace matches on
the start ID, and only calls for the start's own repository count. It saves
the call-in in the background, so the call isn't slowed. Mergepace waits 10
minutes for that first call before counting a start as missed, but a run
that calls in later still counts as working.

Mergepace also saves, with the agent, the last start ID it called in with.
The Agents page uses it to show each run Mergepace started on the agent that
is that run, even when the agent's name doesn't end in the start ID, so the Agents page and Today count the same agents. Only for a run no agent
named or saved does the page fall back to the agent from the same launcher
that called in last.

A connector call counts only from the start's **owner**: the GitHub account
the launcher's `runs_as` names (or, once its run has called in, the account
it called in as). A call from any other account is ignored, so it doesn't
count, even though the agent did call. If a launcher with `runs_as` looks
broken for this reason, the agents are signing in to the connector as a
different account. Either have them sign in as the `runs_as` account, or
remove the launcher and add it again with the account they do sign in as in
`runs_as`. A launcher without `runs_as` counts a connector call from any
account.

A name that doesn't end in `-s-` and 4 to 32 hex characters has no start
ID; its calls work as before.

## Failed and limited launchers

When a launcher answers a start with `failed` (it refused or couldn't be
reached), Mergepace doesn't hold it for the hour: it tries it again after a
short wait that grows with each failure in a row, **2, 5 and 15 minutes**,
then once an hour while it keeps failing. So one passing failure costs a few
minutes, not an hour, and a launcher that is really down uses at most 4
starts in its first half hour, so it can't use up the day's starts. A start
that is sent ends the run of failures. **Test** on its row tries it at once,
and a Test that passes clears the wait right away.

When it answers `limited` (HTTP 429), Mergepace waits as long as the
launcher's `Retry-After` says, and up to an hour when it doesn't say. The
time is saved with the start, so a restart or another server copy waits
the same, and the Agents page shows the same time.

While a launcher waits, its row on the Agents page says **Failing** or
**Limited** (not Connected), with when it last failed, the cause it
answered, and when Mergepace tries it again. If a pull request waits for a
reviewer and every launcher that could start it is waiting, **Needs you**
says so instead of "Everything it needs is connected". Mergepace tries the
launcher again on its own when the wait ends: you don't have to press
anything.

## When an account runs out of credits

Credits belong to an account at one AI provider, so when one run says it
stopped because that account's plan is used up (its final usage report ends
with `plan_limit`), Mergepace holds **every** launcher that uses that
provider's account, in every repository and every workspace, for builders and
reviewers alike: a stop in one workspace also holds the same account's
launchers in another. Launchers that sign in as the same login but run
another provider's agent keep starting:

- Launchers of the same agent and login count as one account: one of them
  out of credits holds them all.
- An agent that can run several providers' models says which provider
  refused (`provider` on its final usage report, see
  [Usage](../usage.md)). Its launchers and those of that provider's agent,
  with the same login, are then held together.
- When Mergepace can't tell the provider, it holds only the launcher whose
  run stopped.
- Mergepace never sees or saves a provider's key, also not to tell two
  accounts apart. A stop reported while Mergepace was down counts too, for
up to a day. You don't have to press anything, and none of them is marked broken:

- **One start checks whether the credits are back.** It comes at the reset
  time the run reported for its plan, or, with none, 30 minutes after the
  stop and then once an hour. A reset more than a day away is checked once a
  day until then. The check is one builder start, made only when there is
  builder work to start, so a run with nothing to do doesn't use it up. The
  repository whose run stopped gets the first few minutes to make it, so the
  interrupted task is the one continued first; after that any repository
  whose launchers sign in as the account may make it, so the check still
  comes when that repository can't start a builder.
- **One run that calls in frees them all.** Once a run of that account,
  started after the stop, calls Mergepace, its launchers start again over
  the next few minutes, each at its own time, never all at once. A run of
  the same login and another provider frees nothing.
- **Another account takes the work over meanwhile.** When a launcher of
  another account (another login, or the same login at another provider),
  or of another agent tool, can build for the repository,
  Mergepace starts it for the interrupted task at once: it doesn't wait for
  the next merge because of the run that stopped. The agent gets a
  [resume note](../saved-work.md#the-next-run-goes-on-from-it) and goes on
  from the saved work. The usual limits decide this start like any other: the
  starts a day, the pace, "Most agents at once", the roles the launcher
  serves, and its tier (a strong task never goes to a weaker agent). With no
  such launcher, the task waits for the credits to come back.
- **Mergepace never turns on paid extra usage.** It doesn't buy credits,
  doesn't change your plan or an "extra usage" setting at your agent's
  service, and doesn't ask an agent to. It only waits, or uses another
  account you connected.
- **The builder still can't be the reviewer.** Where a pull request needs
  another person's approval
  ([`review.other_person`](../merge-rules.md)), everyone who worked on the
  task built it: the account that stopped and the one that took over. Neither
  one's approval counts.
- **Nothing gets looser.** The check is an ordinary start: the starts a day,
  the pace, a pause and Watch only still decide it, and it never counts
  toward a launcher being broken.
- Mergepace keeps what the launcher's service answered to each check (its
  status in Mergepace's own words, never a token or the answer's body), so
  what a service says when credits are out can be learned.

A launcher's account is the connector account of its newest start that
called in, or its **runs as** account, at the provider its agent runs.
A hold made before holds were kept by provider still holds every launcher of
its login until it is freed. While it waits, the reason on the
Agents page and in repo_status says when Mergepace checks next. On your own
computer, [`mergepace work`](../worker.md#several-roles-several-slots-a-folder-per-start)
keeps the stopped run's folder and goes on in it when its task comes back. Waiting
workers are held per worker key, as for the code host's limit, not here.
The hold is for the account itself, so a stop in one workspace also holds
the same account's launchers in another workspace.

## When the person who added a launcher leaves

A launcher works only while the person who added it still has write access
to the repository it starts agents for. Once they lose it, Mergepace starts
nothing through that launcher there, in any role, and gives it no Test start
of its own. `repo_status`'s `held` and the Agents page say why, for example
"Builder is stopped: octo, who added it, no longer has write access to
acme/app". Its secret isn't opened or changed. To use it again, give that
person write access back, or set it up again yourself:

- **On the Agents page:** the launcher's row says "Stopped: octo, who added
  it, no longer has write access to acme/app" and offers one button, **Set
  up again**, to the repository's admins. It opens the add form for that
  kind filled in with everything the launcher had (address, roles, task
  size) except its secret: paste your own (for a kind whose secret
  Mergepace makes, it makes a new one and shows it once). **Save and test**
  adds the new launcher with you as the one who added it and running as
  you, then removes the old one with its sealed secret. A launcher set at
  an organization or a project is set up again by that level's admins
  instead, and saved at the same level: its button says **Save**, with no
  test, because its starts are every repository's. Mergepace starts agents
  with it on its next run. The event log gets
  one entry: "Set up again: a builder launcher, added by you, replaces the
  one octo added". If the old one can't be removed, the page says "The new
  launcher works. Couldn't remove the old one: press Remove on it.", and the
  old one stays stopped. A person who is a repository admin but not an
  admin of that organization or project sees "Ask an admin of organization
  acme to set it up again." instead of the button.
- **With the API:** `POST /api/v1/launchers/{id}/set-up-again` with the
  server's own access key, as for adding a launcher. Body: `repo`, and
  `secret` for a kind whose token is pasted; `url`, `tier` and `runs_as`
  only to change them (`runs_as` isn't carried over: it was the person who
  left). The answer is the new launcher, `replaced` (the old one's ID) and,
  when the old one couldn't be removed, `problem`. A launcher that isn't
  stopped this way is refused (409) and nothing changes.

Mergepace checks with the access answer it already keeps: the code host's
`member`, `membership`, `team` and `organization` webhooks make it ask again,
so the launcher stops on Mergepace's next run after the access is removed.
When the access can't be checked (the code host doesn't answer), the launcher
starts nothing on that run, and the Agents page says "stopped: couldn't check
whether octo, who added it, still has write access". Mergepace asks again on
the next run. A launcher added before Mergepace kept the adder's account is
tied to the account its adder's login names the first time it's checked.
Launchers nobody signed in added (with the server-wide access key, or a
worker that waited) keep working as before.

## When the repository was replaced

A launcher belongs to the repository it was added for, by the code host's
own number for that repository, not only its name. If that repository is
deleted and a new one takes the same name, the old launchers start nothing
for the new one: the Today page says the replaced repository's launchers
aren't used, `repo_status`'s `held` says "Builder is from the replaced
repository, so it starts nothing", and a reviewer run started before gets
no approval key (`approval_key_missing` says why).

- **On the Agents page:** the launcher's row says **From the replaced
  repository** and offers one button to the repository's admins, **Use for
  this repository**. It opens a short confirm step: it says what happens,
  and, for a kind where you paste the token, has a field for a new one
  (leave it empty to keep the token it has). Pressing **Use for this
  repository** there moves the launcher to the repository at that name
  now, with its roles, task size and account as they are, and it starts
  agents on Mergepace's next run. Its reviewer runs' approvals count again.
  The event log gets "octo moved a builder launcher from the replaced
  repository to this one" (", with a new token" when you gave one; never
  the token). People without admin access see "Ask an admin of acme/app to
  press Use for this repository." instead of the button.
- Mergepace never does this on its own, and only moves a launcher of the
  same name: one for another repository is never offered. While Mergepace
  can't read the repository's number from the code host, nothing moves and
  the page says to try again in a minute.

## Broken launchers

After 3 starts in a row (sent, or with no answer) that are more than 10
minutes old and never called in, Mergepace marks the launcher **broken**:
the list shows `"broken": "Its last 3 starts never called Mergepace."`, the
event log gets `launcher_broken`, and Mergepace no longer starts agents
through it. A start that calls in resets the count; starts the launcher
refused (`failed` or `limited`) don't count either way, and neither do the
starts that check whether an account's credits are back
([When an account runs out of credits](#when-an-account-runs-out-of-credits)).

When the runs did call but `start_info` refused each of those 3 starts,
the reason says why, with the fix, instead of "never called Mergepace".
For example: `"Its last 3 starts were refused: the account the run signs
in as has no write access to the repository it was started for. Fix:
give that account write access, or sign the run in as one that has it."`
The reason never names a repository: a launcher set at an organization
or a project shows the same reason in every repository using it. A
refused start still doesn't count as called in. The other refusals are a
start already taken by another run, and a run asking more than 3 hours
after its start. If only some of the 3 were refused, the reason stays
"never called Mergepace".

One run is enough when it says itself that it can't open the repository's
code (`start_info` with `end` set to `no_code`, in any role): no run of that
launcher can work. Its reason then is `"Its runs call Mergepace but can't
open the repository's code. Fix: give the agent this repository where it is
set up."`, in the words of the service it runs on where Mergepace knows them.
Only a test whose run opened the code makes such a launcher work again; a
test that only calls in doesn't.

A repository's own launchers that stopped also show on **Today** under
**Needs you**, with the same fix.

To check a broken launcher, fix what's wrong on its side (an expired token,
a disabled task, a receiver that's down), then press **Test** on its row
on the repository's Agents page (repository admins). You don't have to:
Mergepace tests a broken launcher on its own too, so one whose cause went
away (an outage that ended, a token someone renewed, an agent account's
credits that came back) starts agents again
with no one acting:

- the first test comes 30 minutes after the launcher's newest start, then
  one an hour after each test (yours or Mergepace's), until a test run calls
  in. Tests don't count toward the starts a day;
- it tests the launcher's first role, and not while the launcher is paused,
  starting agents is paused for the repository, or it only watches;
- launchers are spread over a few minutes, so many marked broken at once
  aren't tested at once.

Whoever runs the server can also send the [test call](#test) with the
server-wide access key, using the launcher's ID from the list and a
repository it starts agents for:

```sh
curl -X POST https://mergepace.example.com/api/v1/launchers/<launcher ID>/test \
  -H "Authorization: Bearer <server-wide access key>" \
  -d '{"repo":"owner/name"}'
```

When the test run calls in, the launcher works again (`launcher_fixed`) and
the Agents page shows it as **Started again**.

Two server copies can run at once: broken and paused are each saved on
their own, so one copy's pause never undoes another's broken mark, and a
pause never brings back a launcher removed at the same moment.

## When reviewers sign in as the builders' account

This doesn't apply to a routine or webhook whose task is the one setup
line ([../prompts.md](../prompts.md)) and that has `runs_as`: each of its
reviewer runs gets its own approval key from `start_info`, so its
approvals count even when the builders sign in as the same account, and
you don't need to make a reviewer key. This holds for a launcher added
with the server-wide access key too: its `runs_as` account then stands
behind its reviewers' approvals, and its write access is checked on each
one. If such a launcher was held before
it gave these keys, it starts reviewers again by itself. It is held again
only when two of its runs in a row have their approval refused (a run
that got a key but approved without it, or a run that got no key). One
refused run alone doesn't stop it (see below). Without
the setup line (a hand-written prompt that never calls `start_info`),
everything below still applies.

**Use my account for the reviewer connections.** A routine or webhook that
starts reviewers but has no `runs_as` gives its runs no approval key, so
their approvals don't count. Once one of its reviewer runs has its approval
refused, **Setup** says "Your reviewer launcher doesn't
say which GitHub account its runs sign in as", and shows a repository admin
signed in with GitHub the button **Use my account for the reviewer
launchers**. Press it if the routine runs on your GitHub account: each
reviewer launcher of the repository without `runs_as` then runs as you, and
you become the person who added it. Its next reviewer run gets an approval
key, and nothing else about the launcher changes. The button never changes
a launcher that already runs as another login: the answer lists it ("runs
as … ; ask them, or remove the launcher and add it again"). Mergepace
checks with GitHub that you're an admin of the repository each time you
press it; when GitHub can't answer, nothing changes. The same button shows
on the cards below while a launcher without `runs_as` can still be changed
this way. Removing your Mergepace account removes the launchers you added
this way too.

Approvals through the connector count per GitHub account: once any of an
account's connector sessions has claimed a task in a repository, its
connector sessions get no review to do there and their approvals don't
count. When a reviewer run of a launcher whose `runs_as` is such an
account asks `can_merge` (or tries `approve_pr`) through the connector as
that account and gets no review because of it, Mergepace:

- shows on the repository's **Setup** "Make reviewer approvals count":
  "Reviewers run as <login>, the same account as builders, so pull
  requests that need 2 reviewer agents never get them. Pick another
  account for Reviewer · <tier>.", with one button, **Pick an account**,
  that opens Agents › Add an agent. A launcher's runs sign in through the
  routine's own account, so sign in there with the other GitHub account
  and save the reviewer routine: it runs as whoever saves it;
- starts no more reviewers through that launcher (its builders go on), and
  the board's held reason says why and what to do: make a reviewer key, or,
  once its runs sign in as another account, pause and resume the launcher
  on its row on the Agents page (or change its tier);
- doesn't count that launcher's reviewer among the connected agents in the
  agent plan, so the missing reviewer shows next to the hold.

A run that took its start through `start_info` but got no approval key
(its launcher gave none yet) stops before reviewing. `start_info` says why in
`approval_key_missing` (for example "GitHub's API limit", or "its launcher has no
runs_as account"), and `account_claimed_tasks` says when the account claimed tasks in
the repository. That run doesn't hold a launcher that now gives its
reviewer runs a key: the next run gets one. If the next run gets no key
either, `start_info` keeps failing to give one, so Mergepace holds the
launcher again rather than keep starting reviewers whose approvals can't
count. **Setup** then says "Your reviewer launcher's last two runs got
no approval key, so their approvals don't count here", and the board's held
reason says the launcher is getting no approval key for its runs (not "make a
reviewer key"), each with its next step. To fix it, check that the
launcher's task is still the one setup line and that its `runs_as` is the
account its runs sign in as, then pause and resume the launcher on its row
on the Agents page. Updating Mergepace to a new
version does this for you once: a launcher held for getting no approval key
makes one more reviewer start after each update (a restart on the same
version doesn't count), and if that run gets no key either, the launcher is
held again. A launcher held because its runs sign in as the same account
makes one more reviewer start 30 minutes after its last one, and is held
again if that run is refused too; changing the account fixes it for good. A
refusal while GitHub wasn't answering (its API limit was low) holds nothing. A run that
got a key but approved without it also holds the launcher, until that run
approves (or is handed a review) with its key. A run that asked
`start_info` again after its key was given gets none the second time ("its
key was given already"): when the two runs that hold the launcher each got
no key that way or at all, **Setup** and the board say they got no
approval key too, not that they sign in as the builders' account.

## A second reviewer launcher

A merge rule can need 2 reviewer agents (for example for risky files). The
runs of one launcher count as one reviewer, so with one launcher such a
pull request waits for a person. Add a second launcher that starts only
reviewers (a separate routine with the one setup line and `runs_as`), and
Mergepace starts the second review through it once the first launcher's
run approved: the strong one first for a risky pull request. Each
launcher's runs approve with their own approval key and count as their
launcher's reviewer, so the two count as two. See
[merge rules](../merge-rules.md) for how reviewers are counted.

When your first routine starts every role, the second one must sign in as
another GitHub account: a connector account that runs a routine for every
role can use only that routine's starts.

Mergepace ties a run to the account it signs in as when that account is
the launcher's `runs_as` (anyone can name a start ID, so naming one proves
nothing). For a reviewer launcher without `runs_as`, it ties a run to the
account that took its start with `start_info` (only the first caller gets
it). Once one of its runs' approvals is refused, **Setup** warns
about it with **Use my account for the reviewer connections** (see above).
When two of its runs in a row are refused that way, Mergepace also starts
no more reviewers through that launcher, and the board's held reason says
so, until you press that button, make a reviewer key, or pause and resume
the launcher. One refused run alone doesn't stop it: someone else with
write access could have taken that start first. The same holds for a
launcher with `runs_as` whose runs get approval keys: only two refused
runs in a row stop it. Without a refusal yet,
check yourself that its reviewer uses a reviewer key or signs in as its
own account.

Mergepace holds a launcher only while the repository has no reviewer key
(an access key that isn't a builder's, or a reviewer worker key that lists
the repository) that hasn't itself claimed tasks there: a key that took
tasks can't approve in that repository, so it doesn't lift the hold. A
reviewer that asks `can_merge` through the connector but approves with its
key only uses the key when it approves, so once a key exists Mergepace
can't tell such a run from one without a key. A run that is handed a review
itself, or approves, counts as working too.

Make a reviewer key on the repository's Agents page (with the account the
launcher's `runs_as` names: another account's key is refused) and give it
to your reviewer, so it asks for reviews and approves with the key
([the connector docs](../connector.md)), or let a launcher that signs in
as another account start reviewers. Once a key is made, the launcher
starts reviewers again. If you fixed the launcher's setup another way
(for example, its runs now sign in as another account), change its tier
or pause and resume it: the warning on **Setup** goes at once, and
Mergepace starts a reviewer through it again,
and holds it only if that run's approval is refused too. If you make a key but don't give it to the
launcher, its approvals still don't count, but Mergepace can't tell, so
check the key is in the launcher's setup. Mergepace looks at the reviewer
starts of the last day, so it forgets a refusal after a day (sooner on a
very busy repository, where older refusals are forgotten first).

## The API

All addresses take `Authorization: Bearer <token>`. Request bodies are one
JSON object, at most 16 KB, with nothing after it. Errors are JSON
`{"error": "..."}` and say what to fix. A method an address doesn't take
answers 405, with the ones it does in `Allow`.

### Add a launcher

Repository admins connect the routine and add webhooks on the Agents page
([On the Agents page](#on-the-agents-page)); the API is for whoever runs
the server, and for the other kinds.

`POST /api/v1/launchers` with `repo`, `kind`, `url`, `runs_as` (needed when
it serves both roles), optionally `roles` and `tier`, and, for kinds where you
paste it, `secret`.

Mergepace starts a new launcher once as a test right after it's added (not
for workers, and not while starts are paused). See [Test](#test).

```sh
# A kind where you paste the token: serves builders and reviewers
curl -X POST https://mergepace.example.com/api/v1/launchers \
  -H "Authorization: Bearer $MERGEPACE_API_TOKEN" \
  -d '{"repo":"acme/app","kind":"claude_code_task","url":"<Fire URL>","secret":"<token>","runs_as":"octo"}'

# A kind where Mergepace makes the secret, for builders only
curl -X POST https://mergepace.example.com/api/v1/launchers \
  -H "Authorization: Bearer $MERGEPACE_API_TOKEN" \
  -d '{"repo":"acme/app","kind":"webhook","roles":["builder"],"url":"https://ci.example.com/start"}'
```

- `roles`: `["builder"]`, `["reviewer"]` or `["builder","reviewer"]`, and
  `"planner"`, `"improver"`, `"qa"`, `"security"` and `"triage"` may be added to these
  or given alone (`["planner"]`, `["improver"]`). Left
  out, a `webhook` or `claude_code_task` launcher serves builder and
  reviewer, plus planner while the repository's planner setting is on
  (`questions` or higher) and improver while its `improver` setting is on
  (a setting Mergepace can't read counts as off); a worker or
  start event launcher serves one, so give it. `role` (one role, e.g.
  `"role":"builder"`) is the older form and still works, but not together
  with `roles`.
- `runs_as`: the GitHub login whose connector sessions the launcher's runs
  use, e.g. the person whose Claude routine it fires. Its starts' usage is
  then reported only by that login, over the connector or through a key
  they made ([usage](../usage.md)). A launcher that serves both roles needs
  it: a call from that login's connector can then take tasks or approve
  only with its start's ID in the agent name, so each run is held to its
  start's role. Approvals count per GitHub account, not per session: a
  launcher that serves both roles through one login's connector can't
  approve once it has claimed a task, so its reviewer needs a reviewer key
  from **Agents › Access keys** (made by the `runs_as` account) or a launcher that
  signs in as another account
  ([when it doesn't](#when-reviewers-sign-in-as-the-builders-account)). A launcher that serves one role may leave it out. Several
  launchers (one per tier, say) may run as the same login: each run then
  uses a start of any of them. It must be a login GitHub knows: Mergepace
  reads that account when the launcher is added and keeps it, so after a
  rename the account keeps the launcher's runs, and whoever takes the old
  login doesn't get them. A launcher added before Mergepace kept the
  account gets it on its first use: Mergepace reads the account that has
  the login then and keeps it. While GitHub can't be read, or when the login
  changed hands before Mergepace kept its account, that launcher's starts
  aren't the caller's own: using them through that login's connector, and
  reporting their usage, are refused (try again in a minute, or set `runs_as`
  again on **Agents**); while GitHub has no
  account with the login, the login is compared.

It answers 201 with the launcher, with `Cache-Control: no-store` (it may
carry the secret):

```json
{
  "id": "l-1a2b3c4d5e6f",
  "repo": "acme/app",
  "kind": "webhook",
  "roles": ["builder"],
  "role": "builder",
  "tier": "standard",
  "host": "ci.example.com",
  "paused": false,
  "created": "2026-11-01T21:30:00Z",
  "created_by": "server-wide access key",
  "secret_shown_once": "<64 hex characters>"
}
```

It answers 422 when the kind isn't one this server has (the error lists
them), the URL doesn't fit the kind, a role isn't `builder`,
`reviewer`, `planner`, `improver`, `qa`, `security` or `triage`, a launcher with several roles has no `runs_as`, the tier isn't `light`, `standard` or `strong`, or the secret is missing (pasted kinds) or given (kinds where
Mergepace makes it). It also answers 422 when GitHub has no account called
`runs_as` ("GitHub has no account called …"), or knows none by that login
that can open the repository; and 503 (with `Retry-After`) while Mergepace
can't read the account from GitHub: try again in a minute. A repository has at most 100 launchers: past that, it
answers 422 and says to remove one first. It answers 409 "This organization's
data is being deleted…" while the organization is being deleted: nothing can
be added, so there is nothing more to do.

### List a repository's launchers

`GET /api/v1/launchers?repo=owner/name`. With an access key, `repo` may be
left out.

```sh
curl "https://mergepace.example.com/api/v1/launchers?repo=acme/app" \
  -H "Authorization: Bearer $MERGEPACE_API_TOKEN"
```

It answers with the repository's start budget, then its launchers:

```json
{
  "repo": "acme/app",
  "start_budget": 24,
  "starts_paused": false,
  "starts_today": 5,
  "budget_left": 19,
  "launchers": [{"id": "l-1a2b3c4d5e6f", "roles": ["builder", "reviewer"], "role": "builder", "kind": "claude_code_task", "...": "..."}]
}
```

- `start_budget`: the starts allowed in any 24 hours ("Agent starts a day");
- `starts_paused`: whether all starts are paused for the repository, and
  `starts_paused_why` why, in words (left out when they aren't). While
  Mergepace can't read the repository's ID from the code host, no agent
  starts: `start_budget` is 0 then, and `starts_paused_why` says so;
- `starts_held`: what holds the starts, when they are held: `watch_only`
  (the repository is in Watch only [mode](../modes.md)) or `paused` (any
  pause, or its settings can't be read right now). Left out when starts
  aren't held;
- `starts_today`: the starts of the last 24 hours that count against the
  budget (a worker start that no worker took doesn't); `budget_left`: what
  is left, never below 0.

Each launcher has its roles (`roles`; `role` is the first, for older
clients), kind, URL host, whether it is paused, why it is
broken (`broken`, when Mergepace stopped using it), and its last start in
the last 30 days (`last_start`: `at` and `result`, one of `sent`,
`pending`, `limited` or `failed`).

### Set the daily start budget

Change it as "Agent starts a day" under **How much agents may do** on the repository's
Agents page (default 24, the server's `pace.daily_starts`; up to 100,000). The API can't change it: no access key
changes settings, the server-wide key included, so
`POST /api/v1/launchers/settings` is refused with 403 "Agents can't change
settings. Ask an admin to change them on the repository's Merging page (or on its Agents page, under How much)." and changes nothing. The budget fields above still show it.

### Pause and resume all starts

`POST /api/v1/launchers/pause-all` and `POST /api/v1/launchers/resume-all`
with `{"repo": "owner/name"}` (see "Pausing all starts" above). Each change
is logged (`launch_paused`, `launch_resumed`, with who made it); pausing a
paused repository (or resuming a running one) changes nothing. It answers
with the budget fields above. Same permission as pausing one launcher.

Pausing is never refused because a saved setting clashes with the server's
settings (after the server's defaults changed, say): it only makes things
stricter. It can still be refused when the code host can't be reached
(503: try again once it is). Resuming checks the repository's saved settings first;
when one needs fixing (for example after the server's defaults changed), it
answers 422 naming it: fix it on the repository's page that holds that setting, then
resume again. When the repository has no saved settings and the server's
own defaults fail the same checks, the 422 says so: fix the server's
`.mergepace.yml` and restart it, or ask whoever runs the server. A 422
saying the server keeps settings for at most 10,000 repositories means
there is no room to save the pause: use the defaults for a repository you
no longer use (or ask the server's admin to), then try again.

```sh
curl -X POST https://mergepace.example.com/api/v1/launchers/pause-all \
  -H "Authorization: Bearer $MERGEPACE_API_TOKEN" \
  -d '{"repo":"acme/app"}'
```

### Pause and resume

`POST /api/v1/launchers/{id}/pause` and `POST /api/v1/launchers/{id}/resume`
with `{"repo": "owner/name"}`. A paused launcher is never used to start an
agent. Pausing a paused launcher (or resuming a working one) changes
nothing.

A launcher paused because an agent it started is paused on the Agents page
can't be resumed here: the answer is `409` with "This launcher is paused
because the agent builder-a is paused. Resume the agent on Agents." Resuming the agent resumes its launcher too. While Mergepace can't
read the repository's paused agents, resuming answers `503`: try again in
a minute.

```sh
curl -X POST https://mergepace.example.com/api/v1/launchers/l-1a2b3c4d5e6f/pause \
  -H "Authorization: Bearer $MERGEPACE_API_TOKEN" \
  -d '{"repo":"acme/app"}'
```

### Change the tier

`POST /api/v1/launchers/{id}/tier` with `{"repo": "owner/name", "tier":
"strong"}` (`light`, `standard` or `strong`). Launchers added before tiers
existed are `standard`; give your strongest agent `strong`, or risky work and
reviews of sensitive pull requests wait. The change is logged
(`launcher_tier_changed`).

### Test

`POST /api/v1/launchers/{id}/test` with `{"repo": "owner/name"}` starts one
run through the launcher now, with a new start ID and the reason "Test from
Mergepace: call next_task, then stop." A launcher with two roles (`builder`
and `reviewer`) can also take `"role"` to pick which one to test, e.g.
`{"repo": "owner/name", "role": "reviewer"}`; left out, it tests the first
role (the one its `role` field shows). A role the launcher doesn't serve
answers 422 and lists the roles it does. It is recorded like any start, and
works on a paused or broken launcher too. Test starts don't count against
"Agent starts a day". While all starts are paused for
the repository it starts nothing and answers 409: resume all starts, then
test again (while saved settings are still loading it answers 503: try
again in a minute). When that run calls in, a broken
launcher works again. When the test started a run through a launcher that
isn't broken or paused, Mergepace looks for work for it at once.

```sh
curl -X POST https://mergepace.example.com/api/v1/launchers/l-1a2b3c4d5e6f/test \
  -H "Authorization: Bearer $MERGEPACE_API_TOKEN" \
  -d '{"repo":"acme/app"}'
```

It answers 200 with what the launcher said, and the role the test start
was made for (`role`: the launcher's first role):

```json
{"id": "l-1a2b3c4d5e6f", "start_id": "s-7f3c01a9b2", "role": "builder", "result": "sent", "detail": "started"}
```

The platform's hourly limit still applies: when the launcher already made
that many starts in the last hour, or its platform answered that its limit
was reached, Test answers 429 with `Retry-After` and when to try again.

### Remove

`DELETE /api/v1/launchers/{id}?repo=owner/name`. The launcher and its
sealed secret are deleted; the record of its past starts is kept.

```sh
curl -X DELETE "https://mergepace.example.com/api/v1/launchers/l-1a2b3c4d5e6f?repo=acme/app" \
  -H "Authorization: Bearer $MERGEPACE_API_TOKEN"
```

A launcher that isn't in that repository answers 404.

# Merge queue

When many agents work in one repository, merging their pull requests one by
one gets slow: each merge waits for CI on the newest main before the next can
go. A code host's own merge queue (GitHub's merge queue, for example) tests
several queued pull requests together and takes out the one that breaks.

With `merge.queue` on, Mergepace adds the pull requests the
[merge rules](merge-rules.md) allow to that queue instead of merging each one
itself. Nothing else changes: the merge rules decide what may merge exactly
as without a queue, Mergepace adds only the exact commit the decision is
about, and only after CI passed. Everything that holds Mergepace's own merge
holds adding to the queue too (**People** picked under **Merging › Who merges**, a
pause, the merges-per-hour cap, changes asked). A pull request that changed
after the decision isn't added; Mergepace looks at it again. Where your code
host has no queue, Mergepace's own merge train does the batching (see
[below](#when-your-code-host-has-no-queue-mergepaces-merge-train)).

> Coming next: refusing to turn the queue on until both Mergepace's check
> and your CI run on the queue's events. Until then, Mergepace adds pull
> requests to the queue as soon as `merge.queue` names one, so do steps 1
> to 3 below first; Setup shows whether they are done.

## What happens to a queued pull request

- **Added:** the board says the pull request is in the merge queue, and
  Mergepace doesn't add or merge it again while it waits there. Mergepace
  saves the commit it added, so a restart, a deploy or another Mergepace
  server doesn't add it again either.
- **Merged by the queue:** once its tests pass together with the pull
  requests ahead of it. The merge's audit entry says Mergepace merged it,
  however long it waited in the queue.
- **Taken out by the queue** (its tests failed in the queue, it conflicts
  with a pull request ahead of it, someone took it out): Mergepace treats it
  like a merge the code host refused. **Needs you** on Today shows it with the reason, and
  Mergepace adds it again after 10 minutes, or sooner with a new commit.
- **Not taken by the queue** (the branch has no merge queue, the app lacks
  the permission): the same, with the code host's answer.

Mergepace's check also runs on each commit the queue tests. It passes only
when Mergepace's check passed on the pull request at exactly the commit the
queue is merging; otherwise it fails and the queue takes the pull request
out. When you pick **People** under **Merging › Who merges**, or pause
everything, it fails for the agents' pull requests, so turning merging off stops the queue
too; a person's pull request still passes.

## Turn it on

1. Turn on the merge queue for your default branch on your code host. On
   GitHub: the branch's ruleset (or branch protection) › **Require merge
   queue**.
2. Make your CI run on the queue's events. Without this, the queue waits
   for your CI on every change it tests and never merges anything. On
   GitHub Actions, add `merge_group` to the workflow that runs your tests:

   ```yaml
   on:
     pull_request:
     merge_group:
   ```

3. Let Mergepace's check run on the queue too: Mergepace's GitHub App needs
   the **Merge group** event, and **Pull requests: Read and write** to add
   pull requests to the queue. Whoever runs your Mergepace server changes
   this in the app's settings on GitHub (**Permissions & events**); Setup
   links them there when the event is missing. Each install of the app then
   accepts the new permission.
4. Set the queue in `.mergepace.yml`:

   ```yaml
   merge:
     queue: github_merge_queue
   ```

   `off` (or leaving it out) is the default: Mergepace merges each pull
   request itself. A repository's own value wins over the server's; write
   `queue: off` to turn off a queue the server's file turns on.

## What Setup checks

While `merge.queue` names a queue, Setup shows one row for it:

- **Pull requests merge through the merge queue**: your CI and Mergepace's
  check both run on the queue's events. Nothing to do.
- **The merge queue would stall**: your CI, or Mergepace's check, doesn't
  run on the queue's events. The queue waits for their results on every
  change it tests, so it would never merge anything. The row says what to
  add (step 2 or 3 above).
- **merge.queue names a queue Mergepace doesn't have**: a typo, or a queue
  this server doesn't have. It counts as off, and the row lists the names
  you can use.
- When Mergepace couldn't check yet, the row says so and is never shown as
  done.

For now Mergepace accepts the setting whether or not your CI is ready, and the
Setup row shows whether the queue would stall. Later, turning the queue on will
be refused until both your CI and Mergepace's check run on the queue's events,
and the refusal will say what to add. Turning it off is never refused.

To tell whether your CI runs on the queue's events, Setup reads your
workflow files on the default branch (on GitHub, the `.yml` and `.yaml`
files in `.github/workflows`) and looks at what each one's `on:` lists. It
reads them only while `merge.queue` names a queue, and only once for each
new commit on the default branch: the answer is saved, so a restart reads
nothing again. A workflow file Mergepace can't read, or that isn't a valid
workflow, makes the row say it couldn't check. Opening the Setup page reads
the saved answer and makes no calls to your code host.

To tell whether Mergepace's check runs on the queue's events, Setup reads
which events your code host sends Mergepace (on GitHub, the events the
Mergepace app is subscribed to). Every install of the app gets the same
events, so this is one read for the whole server, not one per repository.
It happens only once a repository sets `merge.queue`, and the answer is
saved, so a restart or another Mergepace server reads nothing again. It is
read again only when GitHub says an install accepted new permissions, which
is how an app gets a new event, or when the queue's event arrives while the
saved answer says the app doesn't get it (turning the event on doesn't always
ask for new permissions): once the answer says it does, those events read
nothing. If GitHub refuses the read or can't be
reached, the row says Mergepace couldn't check, and it tries again at most
every 10 minutes while a repository sets `merge.queue`.

## When your code host has no queue: Mergepace's merge train

Many private repositories have no merge queue (on GitHub it needs Enterprise
Cloud). With slow CI that means one merge per CI run. Mergepace's own merge
train batches them instead:

- It runs only while your code host's queue is off for the repository and
  at least 2 pull requests are ready: the merge rules allow them on their
  exact commits, their own CI passed, and they are approved as the rules ask.
- Mergepace makes a branch `mergepace/train/<n>` from the default branch's
  latest commit and merges into it up to `merge.train_size` ready pull
  requests, in the merge line's order (see "Who goes first"). It merges the exact commit each
  decision is about, never a newer one.
- A pull request that conflicts with the train is left out. Its line says
  "Left out of the group tested together: it conflicts with #12 in the group." No agent
  is started for it while #12 is still in the train: the conflict isn't on the
  default branch yet, so there is nothing to fix. Once the train lands and the
  conflict is on the default branch, Mergepace starts an agent to fix it, as
  for any conflict, and its start text names the pull request it clashed
  with. The usual limits apply: one agent at a time per pull request, none
  while someone holds its task, and none when "Fix merge conflicts in agents'
  pull requests" is off (**Merging › A change falls behind or conflicts**).
- A train starts your CI once, even when your CI runs on every branch.
  Each commit Mergepace puts on the train's branch while it builds it says
  `[skip ci]`, so it starts no run. Once every pull request was tried,
  Mergepace adds one last commit with the same files that doesn't say it:
  that commit is the one your CI tests. GitHub Actions and most other CI
  services skip a commit that says `[skip ci]`; if yours doesn't, it runs
  once per pull request in the train, as before.
- If fewer than 2 pull requests merge together, there is no train: the
  branch is deleted and pull requests merge one by one as before.
- A train's branch is deleted when its train ends. One train is tested on
  the default branch at a time; a second one can be tested on top of it
  (see "A second train on top of the first" below).
- It needs no new permission: Mergepace's app writes branches with the same
  Contents access it uses to update pull request branches. A code host
  Mergepace can't build trains on yet (today: any but GitHub) keeps the
  train off.

### Which pull requests go into a train

A pull request goes into a train instead of waiting for its branch to be
brought up to date. Mergepace's own merge waits for that when the default
branch moved under it in the folders it changes (or another pull request in
those folders merges first): without a train, Mergepace brings it up to date
and waits for its CI again. With trains on, it joins the next train instead,
after every check Mergepace's own merge makes (merging turned on, not paused,
no changes asked, a task an agent claimed, the merges-per-hour cap and the
stop after a bad merge).

A pull request that can merge as it is merges at once, on its own, while no
train runs. While a train is testing, it waits and goes in the next one: merging
it would move the default branch under the train, whose tests would then count
for nothing. It is checked again as soon as the train ends. When a train
fails and is split (see below), it waits for the parts too, so the split keeps
its place and finds the pull request that breaks it. It never waits longer than
an hour from when the train was built (the first one, when it was split), and
it doesn't wait at all when:

- it fixes a red default branch;
- a train failed with its commit, or left it out.

This is about Mergepace's own merges. A person can still merge at any time, and
so can an agent that merges by itself when `can_merge` allows it.

While a pull request is in a train, Mergepace doesn't bring its branch up to
date: the train's CI tests it on the default branch's latest commit.

### Who goes first

Mergepace puts pull requests in one order, the merge line, wherever it picks
one: trains, bringing branches up to date one at a time, the checks after
merging stops and starts again, and starting reviewers. First to last:

1. the fix for a failing main branch;
2. security fixes: the pull request's task has the `security` label, added by
   someone with write access to the repository (a label added by someone with
   triage or read access, by an app, or by someone whose access Mergepace can't
   read doesn't count);
3. pull requests that waited longer than the merge wait (`target_merge_hours`,
   60 minutes when unset), the longest first;
4. the one that unblocks the most tasks: tasks waiting for its files or for
   its task, and every task that waits for those through `After:` lines,
   each task counted once;
5. the one that has waited longest;
6. the lowest number.

The waiting time counts from when the pull request was first ready, and is
saved. A train that ends, a restart, an update with main or a new push
doesn't reset it, so a pull request never loses its place in line, and newer
ones that unblock more tasks can't keep it waiting past the merge wait.
Changes asked on it, or its own tests failing, start it again.

The place in line never skips a check: a security fix still needs every
approval and test the merge rules ask for. The train's line says who goes
first and why, for example "#12 goes first: security fix." or "#12 goes
first: 3 tasks wait for it.". Reviewers keep one rule of their own: pull
requests that share files, or have changes asked, are reviewed oldest first,
whatever they unblock.

### When the train's CI finishes

Mergepace acts on your CI's events for the train's branch, not on a timer:

- **Passed:** Mergepace merges the pull requests one by one, in train order,
  with the merge method it uses for any merge (squash first). Before each
  merge it decides again, as for a merge of its own: only the exact commit
  that went into the train, and only while the merge rules still allow it.
  Tests failing on the default branch, the stop after a bad merge, a pause or
  a changes request stop the train there. Just before each merge, the pull
  request's merge rules check turns green on that commit, so a repository
  that requires the check lets the merge through. After each merge
  Mergepace checks that the default branch holds exactly the files the train
  tested. If something else merged in between, it stops, and the pull
  requests left go into a new train.
- **Failed:** nothing merges from it.
  - When everything that failed is a test known to be flaky (it failed and
    then passed on one commit of the default branch in the last 7 days) or a
    job whose machine was lost, Mergepace first runs the failed jobs again,
    once, on the same commit. If they pass, the train merges as above and
    the test counts as flaky. If anything fails again, or your CI can't run
    jobs again (on GitHub the app needs Actions: read and write), Mergepace
    goes on as below. This needs no setting in `.mergepace.yml`, unlike
    `ci.rerun_failed_on_main`: it only runs jobs again on Mergepace's own
    train branch.
  - When exactly one pull request in the train changes the file of a failed
    test (or, when none does, a file in that test's folder), it is the likely
    culprit: the others are tested together first, and it alone after them.
    A guess never blames anyone: that pull request too leaves only if it
    fails alone, twice.
  - Otherwise Mergepace splits the train in halves to find the pull request
    that breaks it.

  Each part is tested as its own train (a new `mergepace/train/<n>` branch,
  made from the default branch's head at the time), one after another. A
  part that passes merges as above; one that fails is split again, down to
  single pull requests.
  - A pull request that fails alone is tested once more, alone. If it passes
    then, the check was flaky, not its fault: it merges, and Mergepace counts
    the check as flaky.
  - If it fails again, it leaves the train with the reason "failed in train:
    <the check that failed>", and Mergepace starts an agent to fix it at once,
    as for failing CI: its start text names the check. It merges on its own
    again, as without a train, and it doesn't go into another train on the
    same commit. The rest go on.
  - Tests failing on the default branch, the stop after a bad merge, the
    merges-per-hour cap, or trains turned off stop the split; the pull requests still waiting merge
    one by one, as without a train.
- **A required check never ran:** when everything else on the train passed and
  only checks your default branch requires are missing, the train ends 10
  minutes after it was built and merges nothing. A missing check never counts
  as passed. This happens when a required check runs only on pull requests,
  such as a contributor agreement. Trains then pause, and pull requests merge
  one by one: `repo_status`, Setup and **Merging › Speed** (**Merge changes together**) name the check
  and say what to do. Trains start again when the check isn't required any
  more, or after a push that changes a CI file. To fix it, run the check on pushes to `mergepace/train/**` too.
- **Still running:** Mergepace waits for the next event. It also reads the
  train's CI again each time it checks one of the train's pull requests, and
  exactly when an app's empty check suite stops counting (see
  [Merge rules](merge-rules.md)), so a missed event never leaves a green train
  waiting.

A pull request leaves the train, and the train ends, when someone pushes a
new commit to it, asks for changes on it, dismisses a review, turns it into a
draft or closes it. The others go into a new train with their next check. The
same things take a pull request that waits for the next train off its list.
While a red train is being split, the same things take a pull request out of
the split instead, and the split goes on without it.

Mergepace saves the running train (its number, its pull requests and their
commits, whether its failed jobs already ran again, and while it splits, the
parts still to test and the pull requests that failed alone) and why each pull request left a train, so a restart, a deploy or another Mergepace server picks
it up where it was, and only one of them merges it. A train nobody heard from for 6
hours (its CI never reported) ends when the next one starts. One that a server
was still building or merging when it stopped (a deploy, say) ends after 10
minutes: what it hadn't merged yet goes into a new train.

### Where you see trains

- **Today:** one line for the running train in "Pull requests on their way",
  such as "Tested together: #1431, #1432 and #1433 testing (4 min)", linking to the
  train's branch. Each pull request in it says "Tested together" and links to the
  train.
- **Merging:** in **Speed**, under **Changed less often**, **Merge changes
  together** has the switch and **Most changes together** the most pull requests
  in a train. A workspace's **Defaults** page has the same two, with
  the usual lock for the repositories below. Turning the train off saves at
  once; turning it on lists what gets looser first.
- **Report:** **Test runs saved by testing together**: the pull requests trains merged in
  the period, the train runs they took, and the difference. A train whose pull
  requests all merged counts; a red train counts as a run and merges nothing.
  Mergepace keeps a repository's newest 50 ended trains, so a very busy
  period counts the latest of them.
- **`repo_status`:** `trains` lists the running train (its number, state,
  branch, pull requests and minutes running); it is left out when none runs.
- **Pace:** with trains on, the most merges an hour Mergepace expects is the
  train size × 60 ÷ the median minutes a train's CI took (the trains that
  landed in the last 7 days), instead of 60 ÷ the pull requests' own CI
  minutes. It is used once at least 20 agent pull requests merged in 7 days
  and a train has landed; before that the earlier ceiling stays.

Settings, in `.mergepace.yml` (or under **Merging › Speed**):

```yaml
merge:
  train: auto          # or off
  train_size: 6        # from 2 to 20
  trains_at_once: auto # or 1 to 4
```

`auto` is the default. A value Mergepace can't read counts as `off`, and a
size outside 2 to 20 is refused with what to write instead.

### A second train on top of the first

While a train is tested, the next ready pull requests don't have to wait for
it: Mergepace can test them in a second train, built on the first train's
branch, so their tests run on what the default branch will be once the first
train merges. It saves one whole test run of waiting.

- A second train starts only when 2 or more ready pull requests wait, no test
  job is waiting for a machine on your code host, and the first train isn't
  being tested apart after a failure.
- It merges only after the first train merged in full and the default branch
  holds exactly the files the first train tested. Its own tests may pass
  first: it then waits, and merges nothing until then.
- When the first train fails, loses a pull request (a new push, changes
  asked, closed) or merges only part of its pull requests, the second train
  ends, its tests are stopped, and its pull requests keep their place in
  line for the next train.
- A pull request in the second train that gets a new push, changes asked or
  is closed ends the second train only; the first goes on.
- `merge.trains_at_once` sets how many trains may be tested at once: `auto`
  (at most 2, the default), or 1 to 4, each on top of the one before. `1` is
  one train at a time. More trains use more test machines; they never change
  what may merge. A value Mergepace can't read counts as `1`.

## What a train needs

Two things keep the train off, and Setup shows one row, **Ready pull
requests are tested together in a train**, while a train could run (`merge.train`
isn't `off` and your code host's queue is off). Until both are fine, pull
requests merge one by one as before, and the row says which is missing:

1. **Your CI runs on pushes to the train's branches.** A train is tested on a
   branch named `mergepace/train/<number>`. If your CI only runs on pull
   requests, nothing tests the train and it can never merge. On GitHub
   Actions, add the branches to the `push` event of the workflow that runs
   your tests:

   ```yaml
   on:
     pull_request:
     push:
       branches: ['mergepace/train/**']
   ```

   Setup reads your workflow files on the default branch, as it does for the
   merge queue (saved, no calls when you open the page). A push that changes no
   workflow file keeps the answer without reading anything, and a merge
   decision that finds none starts the read by itself, so a train doesn't wait
   for Setup after each merge. Mergepace counts a `push` with no branch filter, or a filter that lets
   `mergepace/train/1` through. A `push` limited by `paths` or `paths-ignore`,
   a branch pattern with `[`, `]`, `?` or `+`, or a workflow file Mergepace
   can't read counts as "no": the row says it, and so does the train.
2. **Your code host doesn't ask for branches to be up to date.** With "Require
   branches to be up to date before merging" on (GitHub: the branch's
   protection or ruleset, **Require branches to be up to date before
   merging**), every merge after the first needs a new run, so a train saves
   nothing. Turn it off for the default branch. Mergepace reads the rule
   (the branch's protection and its rulesets) at most once every 10 minutes
   for a repository, in the background; Setup shows the last answer.

A fact Mergepace couldn't read yet counts as "no": the row says it couldn't
check and tries again by itself.

## Who merges next on Work

Work shows the merge line above its board, under "Who merges next": each
running train with the minutes it has left, then the ready pull requests that
wait outside a train, in the order they will merge. Each has its reason in a
few words, the same words `repo_status` gives ("security fix", "waited 72 min,
past the 60 min limit", "5 tasks wait for it").

- It lists at most 10 waiting pull requests, then "and 7 more".
- The minutes left are the typical run of the last trains that landed in the
  last 14 days. With fewer than 3 landed trains the minutes are left out.
- It is drawn from what Mergepace has saved, so the page never waits for the
  code host. When nothing is ready and no train runs, the block isn't there.

## On GitHub

GitHub has no REST call for its merge queue, so adding a pull request is the
one GraphQL call Mergepace makes (`enqueuePullRequest`, with the commit the
decision is about as its expected head). It counts against the same API limit
as Mergepace's other calls, and shows under **Report › Tokens › GitHub calls** as
`POST graphql/enqueuePullRequest`.

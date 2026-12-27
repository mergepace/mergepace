# How to handle tests failing on main

When the tests on the default branch (`main`) fail, Mergepace treats it as
the first problem of the repository. You don't need to switch anything on:

- **Merges wait, work goes on.** While main is red, agents keep taking
  tasks, and Mergepace keeps starting reviewers and builders by the usual
  rules, but it doesn't add more agents for new work until main passes.
  The top of Today names the run that failed, such as **"ci" failed on
  main** (**Tests are failing on main** when the run has no name): since
  when, after which merge, and that merges wait for the fix.
- **The fix comes first.** The next free task is the fix for main, named
  for the run that failed, such as `Fix "ci" on main`. An agent takes it,
  changes only what the fix needs, and opens a pull request like any other, which goes through the usual merge rules. If main has a
  newer commit (or a re-run of the failed run) whose tests are still running,
  Mergepace waits for that run first, and starts the fixer only if it fails
  too. It waits only while those tests started less than two hours ago; after
  that the fixer starts even if they're still queued or running.
- **Main's failure isn't the pull request's.** When every test failing on a
  pull request also fails on main (same test name, in any test job), no agent is
  started to fix that pull request: Today and `repo_status` show
  "Waits for main to be fixed" instead of its failing tests. If it fails any
  test main doesn't, or Mergepace can't tell which tests failed, an agent
  is started to fix it as usual. Once main is fixed, an agent is started
  for it if its tests still fail.
- **Only the fix merges.** While main is red, Mergepace merges nothing
  else, and `can_merge` tells agents to wait. The fix still merges when
  merging is stopped after a bad merge, or when the hour's merges are used
  up ([merge rules](../../merge-rules.md#when-mergepace-stops-merging-after-a-bad-merge)).
- **It names what failed.** While merges wait, the merge rules check and
  `can_merge` name the failing runs on main, for example
  `Waiting: "ci" failed on main (since 14:10)`. A run that isn't a test
  counts too: a failing deploy reads `Waiting: "deploy" failed on main`, so
  you can tell it apart from broken tests (see
  [When a deploy fails on main](#when-a-deploy-fails-on-main)).
- **Merges start again** once main passes, and Mergepace adds agents for
  new work again.
- **Merging goes on by itself.** If Mergepace stopped merging after a bad
  merge, it merges again once main has been green for 30 minutes (unless
  the repository waits for a person to press **Resume merging**), also when
  Mergepace restarted in between. Once main is green, **Today** and **Merging** say at about what time that is.

## When the test machine was lost

Sometimes main is red with no failing test: the machine running the tests
(the CI runner) was lost (for
example "The runner has received a shutdown signal"). If every failing run
on main failed that way, the stop after a bad merge says so on Today, on the **Merging** page and in `can_merge`'s answer: "main's CI runner was lost …, not
a test failure. Re-run main's run (link) and check the runner." No fix task
is started. Re-run that run; once main passes, merging goes on as above.
The stop starts and ends exactly as for a failing test.

## When a deploy fails on main

Any run on main that fails holds merges, not only the tests: Mergepace
can't tell for sure that a run doesn't check the code, so it holds rather
than merge on a red main. When the run that failed is a deploy (or another
run that isn't a test), the merge rules check and `can_merge` name it:
`Waiting: "deploy" failed on main (since 02:55)`, while your tests may be
green. The top of Today says **"deploy" failed on main**.

A deploy that fails **once** may be a hiccup, so Mergepace starts no agent
for it yet: re-run it, or let Mergepace re-run it by itself with
`ci.rerun_failed_on_main`. When the deploy **fails again**, on the re-run or
on the next commit too, Mergepace starts an agent with the task
`Fix "deploy" on main`, and that agent's pull request may merge while main is
red, as for failing tests.

A workflow counts as a deploy when the repository's recent runs show other
workflows running on pull requests (or on a merge train branch) and never
this one. In doubt (no recent pull request runs, or a run without a workflow
file), the run counts as a test run and an agent is started at once.

If no code change can fix it (often its runner or its settings), fix what
made it fail and re-run it on main; merges go on once it passes. After 4
agents took the task for the same commit and main still fails, Mergepace
starts no more and tells you under **Needs you**.

## What you do

1. Open the repository's **Today** and press **See the failing run ↗** in
   the first lines (or open the repository's "failed on main"
   line under **Needs you** on **All repositories**, which names the failing
   run too). It shows what failed.
2. If the fix is small, make it yourself on a branch and open a pull
   request. It's the same as any change.
3. If you want no more merges until main is green, pause everything
   until then: see [How to pause everything](pause-everything.md).

If the failure is not in the code (a flaky test, or a test service that is
down), fix the test or its setup the same way, and say so on the pull
request.

Next: [Troubleshooting](../troubleshooting.md#main-failing), or
[How to pause everything](pause-everything.md).

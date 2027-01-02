# `mergepace ci`: skip runs a newer push replaces

Agents push often, and merges to main come in bursts. Each push starts a full
CI run, and most of those get cancelled by the next push halfway through. On
one real repository, 43% of runs ended that way.

`mergepace ci` is a light first step:
1. It waits a moment (`ci.settle_seconds`, default 120).
2. It checks whether the commit being tested is still the newest on its branch.
3. If a newer commit has arrived, it says `run=false`, and the heavy jobs never start. The newer commit's own run covers both.

On GitHub Actions it skips only when the newer commit has a run of the same
workflow. A newer commit pushed with `[skip ci]`, or one this workflow ignores
through `paths-ignore`, has none, so the older run goes ahead. (On other CI
systems it can't see that yet: avoid `[skip ci]` on branches it gates.)
With rebase or fast-forward merges, the commit that lands on main may already
have a pull request run of this workflow; that run counts as covering it.

When unsure, it says `run=true` and never fails the pipeline. It never skips:
- pull requests from forks;
- re-runs (`GITHUB_RUN_ATTEMPT` above 1);
- tag pushes, and any GitHub Actions event other than `push` and
  `pull_request` (schedules, manual runs, merge queues and so on);
- runs where it can't read the branch, can't read its settings, or is given
  flags it doesn't know.

### Have Mergepace open the pull request

When Mergepace suggests the light first step on a repository's Report, and
it may write workflow files there (on GitHub: the Workflows permission), the
suggestion's button is **Open a pull request**. It opens a pull request from
a `mergepace/ci-first-step` branch that adds the `pace` job as its own file,
`.github/workflows/mergepace-first-step.yml`. You merge it: Mergepace never
pushes to the default branch and never merges it. Merging it alone changes
nothing: copy the `pace` job into the workflow file that runs your tests, then
make the slow jobs in that file wait for it, as the example below shows
(`needs: pace` finds only jobs of its own file). Pressing the button
again updates the same pull request and keeps any edits you made on it. Only
people who may change the setup can press it. Without the permission the
suggestion links to this page instead.

## GitHub Actions

```yaml
permissions:
  contents: read
  actions: read     # needed to see the newer commit's runs; without it every run goes ahead

jobs:
  pace:
    runs-on: ubuntu-latest        # keep this small job off your self-hosted runners
    outputs:
      run: ${{ steps.gate.outputs.run }}
    steps:
      - uses: actions/setup-go@v7
        with: { go-version: "1.27" }
      - id: gate
        run: go run github.com/mergepace/mergepace/cmd/mergepace@v0.1.0 ci   # pin a version
        env:
          GITHUB_TOKEN: ${{ github.token }}

  test:
    needs: pace
    # Run unless the gate clearly said "skip", so a broken gate never blocks you.
    if: ${{ !cancelled() && needs.pace.outputs.run != 'false' }}
    runs-on: self-hosted
    steps:
      - run: make test
```

For pull requests, it checks the pull request's own branch and commit, not the
temporary merge commit.

On GitHub-hosted runners each job is billed by the started minute, so a
separate `pace` job costs a full minute on every run. If your tests run there
too, make the gate the first step of the test job instead, with
`continue-on-error: true`, and add
`if: steps.gate.outputs.run != 'false'` to each step after it. If your workflow
already cancels replaced runs (`concurrency` with `cancel-in-progress`), use
`--settle 0` so the gate doesn't wait. Mergepace's own
`.github/workflows/ci.yml` does this.

In that one-job form a skipped run still reports `success`, so a skip shows as a green check.

## Other CI systems

Pass the values yourself, and use `--strict` to get exit code 3 when the run
should be skipped. Stop only on 3; carry on for anything else:

```sh
code=0
mergepace ci --repo owner/name --branch "$BRANCH" --sha "$COMMIT" --strict || code=$?
if [ "$code" -eq 3 ]; then exit 0; fi   # a newer commit's run covers this one
# any other code: run the tests as usual
```

The `|| code=$?` keeps shells that stop on errors (GitLab, CircleCI, `set -e`)
from failing the job on the skip.

It reads GitLab (`CI_COMMIT_REF_NAME`, `CI_COMMIT_SHA`), Buildkite and CircleCI variables
automatically. The repository must be on GitHub for now.

## Tests wait for a kind of machine nobody runs

When a self-hosted machine goes offline, the jobs that ask for its label
wait and nothing says why. Mergepace now shows **Tests wait for a machine**
under Needs you: it names the labels (as `runs-on` lists them), how many
jobs wait and since when. It shows when 3 or more jobs of one kind have
waited 30 minutes or more, none of that kind started in that time, and jobs
of other kinds did. Start a machine that has those labels, or change the
job's `runs-on` to one that is running. It goes away as soon as one of that
kind starts. A long line behind a busy machine of the same kind is not this,
as its jobs keep starting. It reads only the job times and labels Mergepace
already keeps: no extra call to your code host. A host that sends no labels
shows nothing.

## When no tests run on a pull request

If no check has run on a pull request 15 minutes after its last push, and
your repository has seen no tests lately, Mergepace says so in one wording
everywhere: on the pull request list, in the merge rules check and on the
Setup tests row. "No tests ran on this change. If none should, add its folder to "Folders that need no tests" on Merging." The link beside it opens
**Merging › Folders that need no tests**. A pull request that list already covers
never shows this. Nothing merges differently: this only says what to do.

### A repository with no tests at all

When Mergepace has seen no check but its own on any recent pull request, the
Setup tests row has one button: **Open a pull request with a test run**. It
opens a pull request from a `mergepace/test-run` branch that adds one
workflow file, `.github/workflows/tests.yml` on GitHub. The file runs the
repository's tests on every pull request: it picks Go, Node, Rust, Python or
`make test` from the files in the repository, and says so plainly and fails
when it finds none, so no one gets a green check that tested nothing. Put your
own test command in its "Run the tests" step when yours isn't covered.

Before it runs the tests, the file sets up the version your repository asks
for: Go from `go.mod`, Node from `.nvmrc` or `.node-version`, Python from
`.python-version`. Each step runs only when its file is there, so a repository
without one keeps the runner's own version. The setup steps are GitHub's own
actions, pinned by version tag: look at them when you review the pull request
before you merge it. The file stays read-only and uses no secrets.

You merge that pull request: Mergepace never pushes to the default branch and
never merges it. Pressing the button again updates the same pull request and
keeps any edits you made on it. Only people who may change the setup see the
button.

The button needs the GitHub App to have Contents, Pull requests and
Workflows set to read and write. Workflows is optional for the installation:
without it, the row's one action is **Add the file by hand**, which opens
GitHub's editor with the file already filled in, and a line says how to
accept the Workflows permission so Mergepace can open the pull request for
you. If GitHub refuses a press anyway, the row says why in one line and links
to the same editor.

## Starting agents from CI

This page is about the gate. To have your CI start Mergepace's agents, see
[GitHub Actions launcher](launchers/github-actions.md): on Agents › Add an agent › In my CI,
**Open the pull request** adds the workflow file for you (with the optional
Workflows permission, see [the GitHub App](github-app.md)).

## Running failed or stopped tests once more

Three settings run a repository's CI once more: on main
(`ci.rerun_failed_on_main`), when a pull request's run stopped by itself
(`ci.rerun_stopped_on_pulls`), and when a builder reports a flaky test
(`ci.rerun_reported_flaky_on_pulls`). Each writes to your repository's CI,
so each needs the GitHub App's **Actions: read and write** permission.

Where nobody set them, they are on by default in **Hand out work** and
**Full**, once the App already has that permission. Without it they stay
off, and nothing asks you for it because of this. In **Watch only** nothing
is run again. Before the first re-run, **Needs you** says so ("Run failed or
stopped tests once more", with **Turn off**), and nothing is run again for
24 hours, or until you press **Keep them on**. If the permission is
accepted later, that notice comes then.

`false` for one of them in your repository's `.mergepace.yml`, an off under
**Merging › Tests fail at random**, or a lock above keeps it off. The
limits stay: each run or commit is run again at most once.

## Flaky tests on main

A flaky test fails and then passes on the same commit. On your default
branch, one such failure would hold every agent's new work until a fixer
repairs main. Mergepace tries once more first where this is on (by default,
see [above](#running-failed-or-stopped-tests-once-more)). To turn it on
yourself, add this to your repository's `.mergepace.yml`:

```yaml
ci:
  rerun_failed_on_main: true
```

It can also be set in the app: **Run them again on main?** under **Merging ›
Tests fail at random** on a repository's page, or once for a workspace on its
**Defaults** page (**When something goes wrong**) and every repository below
follows. A level above can lock it
off; then a repository's `.mergepace.yml` can't turn it on. A server's own
`.mergepace.yml` can lock it too (`lock: {ci.rerun_failed_on_main: {mode:
locked}}`, or `mode: stricter` to let repositories only turn it off), and
that lock holds for every repository, also before its settings move to
levels. A lock Mergepace can't read counts as off.

When a workflow run on the default branch's newest commit fails, Mergepace
asks GitHub to run only its failed jobs again, once for that run:

- While they run (at most 30 minutes), main counts as broken: merges wait,
  agents keep working without the number of agents growing, and no fixer
  starts yet.
- If they pass, main is green again, the failure is counted as a flaky
  test (Stuck now and Report show it), and no fixer starts.
- If they fail again, GitHub refuses, or they haven't finished after 30
  minutes, main is broken as usual and a fixer starts.

Mergepace never re-runs a run that was already re-run (by it or by a
person), a run of an older commit, or a pull request's run. It acts on the
run's result as GitHub sends it, not on a timer.

It writes to your repository's CI, so it is off by default, and it needs
the GitHub App's **Actions: read and write** permission (see
[the GitHub App](github-app.md)). Without that permission GitHub refuses
the re-run, and Mergepace starts a fixer as it does with the setting off.
Setup then shows "Re-running main's failed jobs isn't allowed", with a
**Review on GitHub** link to the App's installation page (for an
organization's repository, on the organization's installations, where an
owner of the organization accepts it): accept the **Actions: read and
write** permission there. Mergepace doesn't check the permission on its
own: the row goes away as soon as GitHub tells Mergepace the permission was
accepted, the next time GitHub accepts a re-run, or when you turn the
setting off.

With the setting off, nothing is re-run. Either way, when the test (or
job) that broke main also failed and then passed on one commit before,
the fixer is told: "This test was flaky before: [name]. Make it reliable,
don't just retry it."

### Quarantined tests

When a test fails on the default branch and then passes on a re-run of the
same commit (yours, or Mergepace's with the setting above), Mergepace puts
it on the repository's quarantine list. Mergepace keeps the list itself,
across restarts; it only needs the flaky test issues turned on
(under **Merging › Tests fail at random**, or `flaky: {issues: true}`, see
[Flaky tests](stats.md#flaky-tests)).

While the test is on the list and its "Flaky test: [name]" issue is open,
a failure on main of only quarantined tests doesn't count main as broken:
new work isn't held, no fixer starts, and nothing merged is stopped.
Without such an open issue the test doesn't count as quarantined, and a
failure breaks main as usual. The same goes for tests that fail together:
when one CI job names 3 or more flaky tests at once, they get one issue for
the job and none of them is quarantined, so a failure of them on main breaks
main as usual.

A job that failed only in a setup step (a runner that couldn't pull a
container image, say) and then passed on a re-run is not a flaky test: no
test ran. Mergepace opens, reopens and comments on no "Flaky test" issue for
it and doesn't quarantine anything. It uses the same check as for a failed
pull request (the built-in setup steps and your `ci.setup_steps`). If it
can't read which step failed, the job counts as before.

- When a quarantined test fails on main, Mergepace comments on its
  "Flaky test: [name]" issue with the commit and the run, at most once a
  day (when `flaky: {issues: true}` is on, as for the other comments there).
- Open flaky issues of quarantined tests are handed to agents first, right
  after urgent tasks, so the fix doesn't wait behind other work.
- The test leaves the list when its issue is closed.
- Mergepace closes the issue itself, with a comment saying why, when the
  test is fixed: a pull request merged into the default branch, or an
  issue someone with write access closed as done, names the test or the
  issue (`#12`); or the test's CI job has passed 20 times on main with no
  failure, and the test hasn't failed there for 7 days. Any failure of
  that job on main starts the count again. It only closes issues
  Mergepace opened, only while `flaky: {issues: true}` is on, and acts on
  the code host's events, never on a timer. If the test is flaky again,
  Mergepace opens the same issue again.
- Where `flaky: {issues: true}` is off, Mergepace writes nothing to the
  repository by itself. Instead, when the same facts say a test is fixed,
  Today › Needs you shows **Looks fixed: close?** with one button, **Close
  it**. Someone with write access presses it, and Mergepace writes the same
  comment and closes the issue. It shows saved facts only and never waits
  on the code host. If you press it from an old page after the test failed
  again, nothing is closed.
- The list holds at most 10 tests. When it's full, a new flaky test isn't
  added (one whose issue closed, or that has had no issue for a day, makes
  room first), and its failures break main as usual.
- Main still counts as broken when anything else failed too: another test,
  a job that names no tests, a lost runner, a job that's still running or
  was cancelled, or a commit status. So does anything Mergepace can't read.
- Test names come from your CI's failed-test reports (on GitHub, the
  failed job's annotations), and only from re-runs on the default branch,
  never from a pull request's.

## Settings

```yaml
ci:
  settle_seconds: 120   # 0 turns the wait off
```

## Stopped runs on pull requests

A run can stop without any test failing: GitHub cancels it, it never
starts, its runner dies in the middle of a job, or a job fails while it sets
up, before any test runs (for example a database container that won't start
on the runner). To let Mergepace try once
more, an admin turns it on under **Merging › Tests fail at random**, or add this
to your repository's `.mergepace.yml`:

```yaml
ci:
  rerun_stopped_on_pulls: true
```

When the newest commit of an open pull request has a workflow run that was
cancelled or failed to start, whose runner was lost, or whose failed jobs all
failed before any test ran, Mergepace asks GitHub to run it again, once:

- A run where any test ran and failed is never run again. A job counts only
  when it failed while setting up, or when its runner died before any of its
  steps failed. If another job failed on its own, the run is left alone.
- No agent is started to fix a run whose runner was lost, with this setting
  on or off: there is nothing to fix. A merge train whose runner was lost is
  tested again once by itself.
- A run on its second attempt or later is never run again, and a run of an
  older commit is left alone.
- If it stops again, or GitHub refuses, Stuck now says so and **Run again**
  stays a button there.
- A cancelled run never counts as passed: merges wait for the new run.

A job that fails in setup tests nothing, with this setting on or off, so no
agent is started to fix it: Stuck now says the tests never ran, names the
step, and offers to run it again. GitHub's own setup steps (**Set up job**,
**Initialize containers**) count already. If your workflow has setup steps
of its own, such as a composite action that checks the runner's disk, name
them, exactly as the job's log shows them:

```yaml
ci:
  setup_steps:
    - Run ./.github/actions/check-disk
```

A summary job that runs after the others and fails only because they did
counts as part of the same failure. A step that ran after the setup step,
or another job that failed on its own, still counts as failing tests.

It acts on the run's result as GitHub sends it, not on a timer. It writes
to your repository's CI, so it needs the GitHub App's **Actions: read and
write** permission, the same as `rerun_failed_on_main`, and is on by default
only where that permission is already there (see
[above](#running-failed-or-stopped-tests-once-more)). Any value but `true`
counts as off.

## Flaky tests a builder reports

Sometimes the only failure on an agent's pull request is a flaky test
outside its change. A builder that finds this reports it, with the test's
name, when it reports its checks. To let Mergepace try that pull request's
CI once more instead of starting another builder, an admin turns it on under
**Merging › Tests fail at random**, or add this to your repository's
`.mergepace.yml`:

```yaml
ci:
  rerun_reported_flaky_on_pulls: true
```

Then, after the report, Mergepace asks GitHub to run the failed jobs of the
pull request's newest commit again, once:

- No other builder starts for that commit until they finish.
- If they pass, the test is noted as flaky, as for any re-run that passes.
- If they fail again, the failure counts as real: a builder starts as usual,
  and its instructions say the jobs were already run again and failed.
- Each commit is run again at most once, whoever asks, and a commit with a
  run already on its second attempt is left alone. A new push starts over.
- If no result arrives within an hour, a builder starts as usual.

It acts on the builder's report, not on a timer. It writes to your
repository's CI, so it needs the GitHub App's **Actions: read and write**
permission, the same as `rerun_failed_on_main`, and is on by default only
where that permission is already there (see
[above](#running-failed-or-stopped-tests-once-more)). Any value but `true`
counts as off. With it off,
the builder is told to say on the pull request which test is flaky.

## A failure shared with other pull requests

When a pull request's CI fails only in tests that also fail on several
other open pull requests (in the last 24 hours), the cause is shared, not
this pull request's: Mergepace waits for the shared fix instead of starting
an agent to fix the pull request. By default 3 other pull requests make a
failure shared. To change that, add this to your repository's
`.mergepace.yml` (or the server's file, for every repository):

```yaml
ci:
  not_mine_other_prs: 5   # a whole number from 2 to 20
```

A lower number blames the shared cause on less evidence, so the lowest is
2. A value that isn't a whole number from 2 to 20, or a file Mergepace
can't read, counts as not set: 3. A value in the repository's own file
wins over the server's.

When one job names 3 or more flaky tests at once, Mergepace opens one issue
for the job instead of one per test (see
[a test that fails at random](guide/how-to/fix-a-flaky-test.md)).

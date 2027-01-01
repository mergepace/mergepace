# The simulator

The simulator runs Mergepace's real server and dispatcher against a fake code host, fake CI and fake agents, on a simulated clock. It shows how many pull requests merge an hour, how long they take, what they wait for and what the server costs, at 1, 10 or 100 agents, without touching GitHub or starting a real agent. It makes no real API calls and no AI calls.

Design: [`design/launch/README.md`](design/launch/README.md), "From 1 agent to 1,000 or more", "The simulator". This is build step 2: 1 to 100 agents. Runs at 1,000 and 5,000 agents, the nightly run and its Roadmap comment come later (build step 9).

## Run it

```sh
mergepace sim --agents 10 --repos 2 --hours 8
```

The same runs, as tests:

```sh
go test ./internal/sim -run TestScale -sim.long -v   # 1, 10 and 100 agents, 8 hours each
go test ./internal/sim -run TestSmoke -v             # the short run every test run makes
```

8 simulated hours took 3 seconds at 1 agent (1 repository), 11 seconds at 10 agents (2 repositories) and 83 seconds at 100 agents (10 repositories), measured on a 4-core cloud machine with `mergepace sim` (no `-race`). The same runs with `go test -race` or on 2 cores take longer: 100 agents can take about 2 minutes. At 10 agents, 48 merges (6.0 an hour); at 100 agents, 368 (46.0 an hour). Those numbers move when the simulator or Mergepace changes: run it again before you quote them.

| Option | Default | What it sets |
|---|---|---|
| `--agents` | 10 | Agents that can run at once, spread evenly over the repositories (at least one each). |
| `--repos` | 1 | Repositories. |
| `--orgs` | 1 | Owners the repositories are spread over. Each owner is one installation with its own code host budget. |
| `--hours` | 8 | Simulated hours, up to 168. |
| `--step` | 1m | How far the clock moves each round (1s to 10m). Smaller is finer and slower. |
| `--task-time` | 30m | How long a builder takes for a task. A fix takes half. |
| `--review-time` | 10m | How long a reviewer takes for a review. |
| `--agent-fail` | 0.05 | Share of agent runs that end without doing their work. |
| `--tasks-per-run` | 3 | Tasks a builder takes before it stops. |
| `--min-agents` | 1 | Each repository's "fewest agents" setting. Above 1, builders start a minute apart until that many work, without waiting for a merge. |
| `--org-agents` | off | Agents for each organization as a list, e.g. `1000,5`: the first (`org1`) is the noisy one. It replaces `--agents`, `--repos` and `--orgs`, and the report adds a line for each organization. See "One noisy organization next to a small one". |
| `--org-calls` | off | Calls a minute `org1` may make; above that it is refused. The other organizations keep the server's default. Off: the default for everyone. |
| `--host-limit-rate` | 0 | Share of agent runs stopped by the code host's limit on their own calls. Each such run ends without its work and reports it, and its launcher waits for the reset. |
| `--host-limit-reset` | 30m | How long after such a run the code host's limit resets. |
| `--workers` | 0 | Start the agents through waiting workers (as with `mergepace work`) instead of launchers: this many worker keys per repository and role, each running one agent at a time (up to 100). 0 uses launchers. |
| `--host-limit-account` | off | With `--workers`: a run the code host's limit stopped holds every worker key of its repository (they run as one account), not only its own. |
| `--ci-time` | 10m | How long one CI run takes once it has a runner. |
| `--runners` | 20 | CI runs at once per repository; 0 means no limit. |
| `--ci-fail` | 0.1 | Share of pushes whose CI fails until an agent fixes them. |
| `--flaky` | 0.05 | Share of CI runs that fail but would pass if run again. |
| `--hourly-limit` | 5000 | Code host calls an hour per installation; 0 means no limit. |
| `--writes-per-minute` | 80 | Code host writes a minute per installation (a secondary limit). |
| `--writes-per-hour` | 500 | Code host writes an hour per installation (a secondary limit). |
| `--seed` | 1 | Random seed. |
| `--json` | off | Print JSON instead of text. |
| `--log` | off | Print the server's and the dispatcher's log to stderr, with the simulated time on each line. |

Times vary by ±25% around the value you give, so agents and CI runs don't move in step. The same seed gives the same report, apart from what the wall clock and the machine measure (how long the run took, CPU, memory and answer times): agents and repositories are handled one at a time, in a fixed order.

## One noisy organization next to a small one

This run checks the caps per organization on a shared server (design: "Limits per organization on a shared server"). It runs a small organization (5 agents) alone, then next to a large one (1,000 agents) whose calls a minute cap and waiting worker slots cap are set low enough that it reaches them. Each organization also has waiting workers that open a wait every round. It passes when:

- the small organization's `next_task` and `can_merge` answer times (95th percentile) stay within 20% of the run without the large one, plus 10 ms, because answers of a few milliseconds vary by more than 20% from run to run on any machine;
- none of the small organization's calls is refused, and none of its waits is refused for waiting worker slots;
- the large organization is refused for its calls a minute and for its waiting slots at least once (otherwise the run shows nothing, and it fails saying so).

```sh
go test ./internal/sim -run TestNoisyLong -sim.long -v   # 1,000 agents next to 5, 4 hours each run
go test ./internal/sim -run TestNoisyShort -v            # 80 next to 3, 2 hours: runs with every test run
mergepace sim --org-agents 1000,5 --org-calls 10         # the same agents and calls cap, one run, from the command line
```

The nightly run takes about 40 seconds. In code, `sim.NoisyDefaults().Run(ctx)` returns both reports and what failed. Settings: `Config.OrgAgents` (agents for each organization, `org1`, `org2` …: one repository for each 20 agents) `Config.OrgCalls` and `Config.OrgWaitSlots` (the calls a minute and the waiting worker slots caps for `org1` only; every other organization keeps the server's default) and `Config.OrgWaits` (how many waiting workers each organization opens a wait for every round). The report then adds a line for each organization: its calls, how many were refused for its calls a minute, its waits and how many were refused for its waiting slots, and its answer times. On the command line, `--org-agents` and `--org-calls` run the agents and the calls cap; the waiting workers belong to the `Noisy` scenario.

Answer times are wall-clock. To measure what Mergepace's own state (the large organization's claims, lists and limits) costs the small organization, the agents of the other organizations take their turn each round before `org1`'s, and answers in the first 30 simulated minutes (each repository's first reads) aren't counted.

## The no-stall checks

Every run, in every scenario, checks each repository once a simulated minute for work that stands still with nothing saying why. A run that breaks one fails, and the failure shows the repository's timeline around the break. N is 15 simulated minutes (`stallAfter` in `internal/sim/check.go`): the clock moves a minute a round, a reviewer takes about 10 and a CI run about 10, so nothing healthy waits 15 with nobody working and nothing held.

It fails when:

1. **Ready work waits.** A task is ready, no agent is running and the `held` lines of `repo_status` say nothing, for more than 15 minutes.
2. **A green, approved pull request isn't merged.** Its newest commit passed CI and has an approval, and it stays open for more than 15 minutes while nothing says why: no held line that names this pull request (a line about another one, or about none, doesn't count), main isn't red, merging isn't stopped.
3. **A merge stop doesn't end.** Main has been green for 30 minutes (`BreakGreenFor`) plus 15, and `can_merge` still says merging is stopped.
4. **Fixers wait on each other.** For more than 15 minutes nobody runs and every hold says a fixer waits for another pull request's files.
5. **Flaky tests count main as red.** Main is red only in tests that failed and then passed on a re-run of the same commit, and that the quarantine list holds (its issue open), and for more than 5 minutes (`flakyGrace`) the dispatcher holds merges because main is broken, while agents keep taking new work.

Two named causes outside the dispatcher excuse 1 and 2: the code host refused Mergepace's own calls for its hourly budget, or Mergepace holds new work for that budget.

How to read a failure: each one names the repository, what broke and when (time since the start of the run), then the 20 rounds before and the 20 after, one line a round: `ready` (ready tasks), `agents` (running), `held` (the dispatcher's hold codes), `approved+green` (pull requests that should merge), `main` and `merge_stop`. The line before "the break was seen here" is the last round that looked fine; look for the round where `agents` fell to 0 or `held` went empty. Fewer than 20 rounds before means it broke early in the run. To run one scenario again: `go test ./internal/sim -run TestName -v`, or `mergepace sim` with the same options and seed.

`Config.SharedFilePulls` opens pull requests at the start that each change a file of their own (a file and its test) and one they share, and fail CI: each needs a fixer that needs the other's files (the case of #3847). Its scenario, `TestFixersNeedEachOthersFiles`, fails when that fix is reverted in `internal/route`: no fix run starts, because each fixer waits for the other.

### Through a restart and with two copies

The same four checks run when the server restarts in the middle of a run and when two server copies share one database (the second part of the no-stall checks). `Config.RestartAt` stops every copy at that time into the run and starts them again; `Config.Copies` (1 or 2) runs that many copies, the agents' calls going to them in turn. The first copy leads every repository, so the dispatcher runs there (one leader copy for each repository).

What the database keeps in a real server is kept across the restart and shared by the copies: the event log (claims among them), the claims, the access keys made, the approvals, the agents seen, and the dispatcher's saved starts. Everything else a copy knows lives in the copy alone and is gone after a restart or missing on a second copy: the router's views of the code host, the merge decisions, Mergepace's own code host budget, the dispatcher's holds and its kept repository locks (a stopped copy's database connections end with it, so its locks are released). The running agents carry on with their keys.

The scenarios, all in `internal/sim/restart_test.go`:

- `TestRestartKeepsWorkMoving`: 4 agents on 2 repositories, the server restarts 70 simulated minutes in, with main breaking at 3 hours, pull requests wait for CI and for reviewers, and fixers work. It also needs merges after the restart, so a run can't pass by doing nothing.
- `TestTwoCopiesKeepWorkMoving`: the same run with two copies and no restart.
- `TestTwoCopiesThroughARestart`: two copies, both restarted.
- `TestRestartWithFixersNeedingEachOthersFiles`: a restart 20 minutes in, while each fixer needs another pull request's files (#3847).
- `TestRestartGreenPullRequestWaitingForAReviewer`: a restart 50 minutes in, with main green, while a green pull request waits for a reviewer and no later event queues its checks. After a restart it needs a merge decision before a reviewer starts, and three paths give it one: the dispatcher works it out itself (#3611, `prDecision` and `planDecision`), the stuck list queues a check for it (`rebuildDecision` in `internal/web/repo.go`), and the reconcile at start (#3622). The run fails with the first two both reverted, so it guards that the restart doesn't leave the pull request without a decision.
- `TestConfigCheckRestartAndCopies`: a restart after the end of the run, and a third copy, are refused.

A restart that leaves work standing still fails with the timeline, as any run does: for example, when the dispatcher's repository lock of the stopped copy isn't released, no agent starts after the restart. In code only: `mergepace sim` has no option for them yet.

The restart scenarios also cover the merge rules check loop and the reconcile at start (`Config.Checks`, on in `restartConfig`). The server gets a fake GitHub App (`internal/sim/app.go`, served by the fake code host: its installations, tokens and the check runs it posts), so it runs the check loop as with a real App. The code host sends signed webhooks for what changes (a new head, a finished CI run: `hooks.go`), once a step, to the first copy. Between steps the loop runs until nothing is due on the run's clock and nothing it started (a commit lookup, a brake recheck) is still reading the code host (`SettleChecks`), so a run stays repeatable. Each server copy keeps its own record of who has write access, timed on the run's clock, so one run never finds an answer an earlier run left behind. At a restart the server saves its sweep facts as it shuts down, and the deliveries of the step it is down for are lost: the reconcile at start (`ReconcileAtStart`) has to find what they said. The sweep facts and posted checks are kept in memory shared by the copies, as the database keeps them (`dbfacts.go`).

Not covered by the check loop yet: its timers (the sweep, the brake and CI-wait looks start again with each step, so only checks that events queue and the reconcile run), main's own CI results as webhooks, and reverting #3611's or #3622's fix: the scenarios still pass with the dispatcher's fallback decision and the start checks taken out, because later events (a review, a push, a finished run) queue the same checks, so those two fixes aren't shown by a failing run yet. Mergepace merging on its own is played only in runs with `Config.Checks` (the restart scenarios and `TestFixersStartAfterARestart`); the other runs merge through the reviewer agents only.

### A flaky test on main

`Config.FlakyMain` (`Tests`, `AgainAt`; in code only: `mergepace sim` has no option for it, and it needs `Config.Checks`) makes main's CI flaky (`internal/sim/flaky.go`). The fake CI host only says what a CI host says; Mergepace's own flaky and quarantine code (`internal/route/flaky.go`) does the rest:

- Main's 2nd run and the ones after it (up to 5 tests to a run) fail in named tests, and the same commit passes when it is run again. The host lists every attempt of the job (check runs with `filter=all`), the tests a failed attempt names (its annotations) and sends the re-run's webhook (a finished run on main with `run_attempt` 2). The server then puts the tests on the quarantine list and opens an issue for each (`flaky.issues` is on in the simulated repository's `.mergepace.yml`).
- From `AgainAt` on, the last group fails once more, on the next main run and the ones queued in the next 45 minutes, with no re-run: main is red for about an hour unless Mergepace leaves the quarantined tests out of it.
- The simulated agents' pull requests never mend a flaky test, so its issue stays open (a closed one takes the test off the list: `internal/route`'s own tests cover that). The list, the failed-test facts and the issues are kept across a restart, as the database keeps them (`memQuarantine` in `flaky.go`).

The scenarios, in `internal/sim/flaky_test.go`, all run the five invariants above and add:

- `TestFlakyTestOnMainDoesNotStopHandOuts`: 3 flaky tests. After the second failure no fix-main pull request is opened, merges go on, all 3 tests are on the list, and the next task handed out is the flaky test's issue (it goes first). With `leaveQuarantined` in `internal/route/flaky.go` (the "doesn't count main as red" part of #3940) taken out, invariant 5 fails: main is held as broken for as long as it is red, and the timeline shows `main=RED(flaky tests only)` with `held=main_broken`; checked on a scratch copy.
- `TestFlakyTestsPastTheQuarantineLimitCountMainAsRed`: 11 flaky tests. The list holds 10 (`route.QuarantineMax`), the 11th isn't on it, and when it fails main counts as red as before: a fix-main pull request is opened.
- `TestFlakyTestOnMainThroughARestart`: the same as the first with a restart between the re-run and the second failure; what the quarantine needs comes from what the database keeps.

Not covered yet: main's failed runs as webhooks (the server reads main's runs, as for every scenario), so the quarantine's part in `NoteMainRun` isn't shown by a failing run.

## What it reports

- **Merges**: in all, an hour, and an hour per repository.
- **Time to merge**: from a pull request opened to merged, and from its builder's start to merged (median, 90th percentile, longest).
- **Waits by cause**:
  - CI runs waiting for a runner;
  - pull requests waiting for a reviewer to start, from CI passing on the head that merged;
  - reviewer started to merged;
  - the dispatcher's held reasons (the `held` lines of `repo_status`), in repository-minutes: 60 means one repository held for an hour, or two for half an hour;
  - `next_task` answers (assigned, wait, empty) and why `can_merge` said no.
- **Code host calls by Mergepace, per installation**: an hour, in all, how many were answered 304 (a conditional read of something unchanged, which GitHub doesn't count against the budget), and how many the host refused for a limit. The agents' own calls to the code host are counted on their own: they use the person's token, not Mergepace's.
- **Main's CI red**: how long main's CI was red, added up over the repositories, and the longest stretch in one. A red main that is fixed within a couple of hours is normal (a flaky run on main); `TestSmoke` fails if one stays red for over 2 simulated hours.
- **Agent runs asked for**: how many runs the dispatcher asked the fake agents for, and how many were refused because the repository had no free agent. The simulator counts every running agent, reviewers included, against the repository's agents; Mergepace's own cap counts claims, so this line shows more refusals than a real server would give. The dispatcher asks again a minute later.
- **Server**: CPU time and memory of the process (the server, the dispatcher, the fake host and the fake agents all run in it, so this is an upper bound), and database queries.
- **Agent runs**: by role and rule, how many ended without their work and, with `--host-limit-rate`, how many of those the code host's limit stopped ("stopped by the code host's limit"). The launchers waiting for the reset show in the held reasons as `code_host_limit`.
- **Errors**: failed calls, grouped. "release: 404" is normal: the claim already ended when the pull request opened.
- **Calls the fake code host doesn't serve**: a list here means Mergepace now reads something the fake host doesn't know yet; add it to `internal/sim/host.go`.

## What is real and what is fake

Real, from Mergepace itself:

- the server and its agent API (`next`, `release`, `can-merge`, `approve`), over HTTP, with an agent key per run;
- the task router, the claims and the merge rules (the default rules: small changes need a reviewer agent's approval);
- the dispatcher: what to start, when, and why it held back; it starts agents through a launcher kind that hands each start to a fake agent;
- Mergepace's GitHub client, with its rate limit handling and conditional reads.

Fake:

- **The code host** (`internal/sim/host.go`): repositories, issues labelled as tasks, pull requests, reviews, merges and the API reads Mergepace makes, with an hourly budget and secondary limits per installation: writes a minute and an hour, and calls at once (100 of Mergepace's calls in flight; one more is refused as a secondary limit, as GitHub does). The agents' own calls don't count against these limits. A planner keeps each repository at twice as many ready tasks as agents.
- **CI**: every push queues a run; runs wait for a free runner, take the run time, and fail at the CI failure rate (until fixed) or the flaky rate (once). A merge starts a run on main; a failed run there makes main broken until a fix merges. Each run has one job, queued when the run was and started when a runner took it, so Mergepace reads the runner wait from it: with few or slow runners the median wait passes 10 minutes and the held reasons show "No new builder: CI jobs wait about N min for a runner."
- **Agents**: a builder asks for a task, works for the task time, opens a pull request that closes it and releases its claim, then asks again (up to `--tasks-per-run`). A builder started for a failing pull request pushes a fix. A reviewer reviews for the review time, approves through Mergepace, asks `can_merge` and merges exactly the commit it names. Each run fails to do its work at the agent failure rate. With `--host-limit-rate`, that share of runs is picked when it starts and stops at its first step, as a run whose own calls the code host refused.
- **Waiting workers** (with `--workers`, or `Config.Workers` in the test scenarios): agents start through worker launchers, as with `mergepace work`, with that many worker keys per repository and role, each running one agent at a time. A run the code host's limit stopped holds only its own key until the reset, or, with `--host-limit-account` (`Config.HostLimitAccount`), every key of its repository (they run as one account that came close to the limit on new content). When every waiting key of a role is held, the held reasons show `code_host_limit` with the reset, and the keys get work again after it.
- **The database**: the dispatcher's starts, launchers and locks are kept in memory (a restart keeps the starts and launchers, and drops the locks); "database queries" counts those calls. The rest of the server runs without a database, as `mergepace serve` does without `DATABASE_URL`.

Not simulated yet: webhooks (the server reads the code host instead), Mergepace merging on its own (reviewers merge), merge conflicts, the merge queue, people's reviews, and the waiting workers' offers (`mergepace work` confirming them): the simulated workers stand in for them at the dispatcher. Only the noisy scenario opens waits, to count the waiting slots caps.

## In tests

`go test ./internal/sim` runs a short simulation (3 agents, 3 hours) every time, including with `-short`, and checks that work merges, that every call Mergepace makes is one the fake host serves, and that limits are counted. The long runs at 1, 10 and 100 agents need `-sim.long`, and fail if one takes over 5 minutes.

## Fix runs

Claims use the run's own clock, in the first store and in the one made at a restart, so a claim that was given back is "just given back" only for a few simulated minutes. With the real clock it counted as just given back for ever, and no run started a builder to fix failing tests. `TestSmoke` now fails when CI failed and not one fix run started, and `TestFixersStartAfterGivenBackClaims` and `TestFixersStartAfterARestart` (`internal/sim/fixruns_test.go`) run with half the pushes failing. The fake code host serves a job by its check run's id (`actions/jobs/<id>`), which a fix run reads.

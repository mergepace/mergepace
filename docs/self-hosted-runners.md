# Self-hosted runners

Mergepace's own CI runs on GitHub's runners (owner, 2026-12-18): every job
gets a fresh VM, so a pull request can never leave anything behind for
`main`'s run. Until then it ran on two self-hosted Linux VMs; that setup is
in this file's history.

If you run CI for your own repository on machines of your own:

- **Never let pull requests from forks run on them.** A runner that keeps
  state between jobs runs whatever a pull request puts in its tests or
  workflow files. In a public repository, keep self-hosted runners for
  pushes to your default branch only, or use fresh VMs per job.
- **Keep the machine that tests `main` apart** from the one that tests pull
  requests when a deploy trusts `main`'s result: a pull request job could
  otherwise change what the next `main` job sees.
- **Workflows that Mergepace starts** (launchers that run a workflow, see
  [launchers/start-event.md](launchers/start-event.md)) follow the same
  rules: run them only on runners that never run code from outside pull
  requests.

## When the nightly stress run fails

Mergepace's own repository runs a nightly stress run of its tests
(`.github/workflows/stress.yml`). If it fails, the code host shows a red ✗
on `main`'s newest commit. That mark is not a broken `main`: Mergepace
follows `main`'s state only from runs that a push to `main` started, so a
failed scheduled run holds no merges and starts no fixer.

A test the run finds flaky (it failed under stress and passed a normal run)
gets a flaky-test issue. While that issue is open, the test is on `main`'s
quarantine list, so a failure of only quarantined tests doesn't count `main`
as broken either. See [Flaky tests on main](ci.md#flaky-tests-on-main) for
the list and its limits. A test that fails the normal run too is broken, not
flaky: the run stays red and it's fixed on `main`.

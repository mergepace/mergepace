# How to fix a test that fails at random

When a test fails and then passes on the same commit, Mergepace lists
**Fix a random test failure:** and the test's name on the repository's **Today**
tab, under **suggestions, no rush**, with when it last failed. It only
reports: nothing is held, no agent starts for it, and it doesn't count as
something that needs you.

It leaves Today once 10 pull requests have merged since it last failed, or
after 7 days. If it fails again, it is back. The Report still counts every
failure of the last 7 days.

## A task already covers it

If an open task's title names the test (or, when the code host named no
tests, the test job), the item says **Being fixed: #N**, links to that
task and is under **Mergepace is on it** instead. There is nothing to copy. Name the test in the title when you write
the task, so Mergepace can find it.

## No task covers it

The item shows a task to copy. Copy it and give it to an agent, or file it
as a task in your tracker with the test's name in the title; the item then
links to it the next time the page loads.

## Many tests fail together

When 3 or more tests failed in one run of a CI job, and in no other, Today
shows them as one item, such as **TestLogin and 2 more tests failed
together**, with their names under Details and one task to copy. They most likely share one
cause, so the task asks to find that instead of fixing each test. If their
issue is open, or each one has its own task, the item says **Being fixed**.

When `flaky: {issues: true}` is on and one CI job names 3 or more flaky tests
at once, they most likely share one cause, such as a data race. Mergepace
then opens one issue for the job, **Flaky tests: [job]**, that lists up to 20
of them, instead of one issue for each. One or two tests still get their own
issues. A test that already has its own open issue isn't listed again.

If the same job fails again, Mergepace adds a comment to that issue, at most
once a day, and opens no second one. It doesn't close this issue by itself:
close it when the cause is fixed. These tests are not put on the quarantine
list (see [Quarantined tests](../../ci.md#quarantined-tests)), so when one
fails on main, main counts as broken and holds new work until it is fixed.
One or two flaky tests are still quarantined, and don't hold work.

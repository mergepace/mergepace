# How to fix a test that fails at random

When a test fails and then passes on the same commit, Mergepace lists
**Flaky test:** and the test's name under **Needs you** on the repository's
**Today** tab. It only reports: nothing is held and no agent starts for it.

## A task already covers it

If an open task's title names the test (or, when the code host named no
tests, the test job), the item says **Being fixed: #N** and links to that
task. There is nothing to copy. Name the test in the title when you write
the task, so Mergepace can find it.

## No task covers it

The item shows a task to copy. Copy it and give it to an agent, or file it
as a task in your tracker with the test's name in the title; the item then
links to it the next time the page loads.

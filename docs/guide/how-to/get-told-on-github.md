# How to get told on GitHub when something needs you

Mergepace can open one issue in your repository, **"Mergepace: waiting for
you"**, and keep it up to date. It lists what needs a person: pull
requests waiting for people, each Setup problem, and work that is stuck:

- tests failing on main for more than 30 minutes;
- tests not starting on pull requests;
- work that can't start because no working connection fits it;
- a pull request the rules allow but GitHub refused to merge.

The full list is in [notifications.md](../../notifications.md), "The
status issue on GitHub". GitHub
tells whoever watches the repository, as for any issue. It needs no sign-in
and no database.

1. On the repository's page, open the repository menu and pick **Setup**, then open **Setup**.
2. Under **Optional**, find "Tell me on GitHub when something needs me" and
   press **Open the pull request**.
3. Merge that pull request on GitHub.

If Mergepace couldn't open it, press **Turn it on ↗** instead. GitHub opens
`.mergepace.yml`, already filled in when the file is new, and you commit it
there. When the repository already has the file, Setup shows the two lines to
add, with a **Copy** button.

If Setup says the status issue needs a permission, press the button it
shows and accept "Issues: read and write" on GitHub, then come back.

Mergepace closes the issue when nothing needs you and reopens it when
something does. To stop, remove the two lines from `.mergepace.yml` (or set
`issue: false`). Mergepace then closes the issue once, with a line saying
why, and leaves it alone until you turn it back on.

More: [notifications.md](../../notifications.md), "The status issue on
GitHub".

Next: [How to pause for a holiday](pause-for-a-holiday.md).

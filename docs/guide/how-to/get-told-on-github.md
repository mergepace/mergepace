# How to get told on GitHub when something needs you

Mergepace can open one issue in your repository, **"Mergepace: waiting for
you"**, and keep it up to date. It lists what needs a person: pull
requests waiting for people, each Setup problem, and work that is stuck:

- tests failing on main for more than 30 minutes;
- tests not starting on pull requests;
- agents that can't be started because no launcher can serve them;
- a pull request the rules allow but GitHub refused to merge.

The full list is in [notifications.md](../../notifications.md), "The
status issue on GitHub". GitHub
tells whoever watches the repository, as for any issue. It needs no sign-in
and no database.

1. Open the repository's **Setup** tab. When setup is done the tab goes
   away: open it from the account menu › **Set up**.
2. Under **Optional**, find "Tell me on GitHub when something needs me" and
   press **Turn it on ↗**.
3. GitHub opens `.mergepace.yml` already filled in. Commit it.

If the repository already has a `.mergepace.yml`, the button opens it for
editing and Setup shows the two lines to add, with a **Copy** button.

If Setup says the status issue needs a permission, press the button it
shows and accept "Issues: read and write" on GitHub, then come back.

Mergepace closes the issue when nothing needs you and reopens it when
something does. To stop, remove the two lines from `.mergepace.yml` (or set
`issue: false`). Mergepace then closes the issue once, with a line saying
why, and leaves it alone until you turn it back on.

More: [notifications.md](../../notifications.md), "The status issue on
GitHub".

Next: [How to pause for a holiday](pause-for-a-holiday.md).

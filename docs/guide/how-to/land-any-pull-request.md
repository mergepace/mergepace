# Land any pull request

Your agents already open pull requests, and you want Mergepace to merge
them. You connect no agent and make no key. Your agent adds a label when its
pull request is ready, and Mergepace merges it once your rules allow it.

## Turn it on

1. Install Mergepace on the repository. On **Connect your first agent**,
   press **My agents already open pull requests**.
2. Pick **Careful**, **Balanced** or **Fast**, then **Turn it on**.
3. Read what changes, then press the button that says it.

This saves your choice, makes the label `land` on GitHub, and lets Mergepace
merge. You're then on **Today**. Only an admin of the repository can do it.

In a repository that already uses Mergepace, it is the switch **Land pull
requests that have no task** on **Merging**, under **Who merges**.

## Tell your agents

Give them this one line:

```
When your pull request is ready, add the label `land`.
```

Put it in the file your agent reads at the start of each run, in the
repository's top folder:

| Your agent | Where the line goes |
| --- | --- |
| Claude Code | `CLAUDE.md` |
| Codex | `AGENTS.md` |
| Grok Build (formerly Cursor) | `AGENTS.md`, or a rule in `.cursor/rules` |
| Orca | It runs other agents, such as Claude Code or Codex: the file of the one you use there |
| T3 Code | The same as Orca: the file of the agent you use there |

Any other agent works the same way: tell it that line where you tell it
everything else. You can also add the label yourself on GitHub.

## What happens then

Open **Today**. The pull request is on the line to main, and you see where it
is: tests, review or merging. With no labelled pull request yet, **Today**
says so and links to the line for your agents.

- **Tests** must pass, as for any other change.
- **A reviewer**: when your choice needs one and no reviewer agent is
  connected, a person with write access approves the pull request on GitHub.
  Nobody can approve a pull request that was opened under their own account.
- **The label counts** when someone with write access puts it on, or an agent
  account you listed. A label put on before you turned this on doesn't count:
  take it off and put it on again.
- **To stop one**, take the label off before it merges.

Mergepace doesn't merge a draft or a pull request from a fork this way.

More: [Merge rules](../../merge-rules.md#land-a-pull-request-without-a-task).
To have Mergepace hand out tasks too,
[connect an agent](../getting-started.md#2-connect-your-first-agent).

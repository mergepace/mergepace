# How to add a second agent

Mergepace hands each task to one agent at a time, so adding a second
agent doubles the work only when there is enough free work. Add one
agent, watch it for a day, then add another.

While nothing can start an agent, **Today**, **Work** and **Agents** say so
with one button: **Connect an agent**, or **Resume** when the connection you
have is paused. A role with nobody to do it reads **Waits for an agent**.
When your rules ask for an agent's review and no reviewer is there,
**Agents** and **Merging** say that no code change can merge until there is
one.

1. Open **Agents** on the repository. If **Needs you** there says a role
   has no agent (such as "No strong builder launcher: add one on the Agents tab"), press the button next to it: it opens **Add an
   agent**.
2. Or open **Connections**, then **Add an agent**, and pick your agent by its
   name: **Claude Code**, **Codex**, **Grok Build** (formerly Cursor), **GitHub Copilot**,
   **OpenCode**, **Google Antigravity** or **Another agent** (a chat app, a
   webhook, a label or a command of your own). When it can run in several places, **Where does it
   run?** asks which, with the recommended one picked: for Claude Code, **A
   routine on claude.ai**. Its steps then show, with what to copy and
   where to paste. The last step, **Has it connected?**, changes by itself
   once the agent has connected. Picking connects nothing. Who it runs as, which roles it starts and its task size
   are filled in from **A ready-made team** (under **Changed less often** in
**Connections**); you don't type them.
3. Follow the steps and press **Save and test**. Its row under **Agents › Connections** shows the test's result.
4. The new agent shows **Waiting for work** until its first start, under
   **Builders**, **Reviewers** or **Planner** by its role. The page shows
   when the next run is due. If nothing happens within 10 minutes after
   that, the page lists what to check.

Check **Today** after a day. **Working now** should show two tasks (open
**Details** on each to see which agent has it). If both wait while tasks are
in **Up next**, the pace is holding them: see
[Concepts](../concepts.md#pace-why-an-agent-waits).

**Agents at once** is the most you allow. When fewer may work for now,
**Today** and **Agents** show the same lower number and say why.

On **Agents**, each role's line counts runs, not accounts: one agent running three
tasks is "3 working". To see whether another agent would help, open **Today**:
if tasks stay in **Up next** while every agent is working, it may.

Under **Connected**, in **Connections**, each one is named by its kind
and where it runs (for example "Webhook at ci.example.com"), with its role
and size under it. An agent in your CI is named by the workflow file it
runs, such as "Start event (CI workflow): mergepace-launcher-2.yml": to add
a second one, open **Add an agent › In my CI** again, and Mergepace makes
it a file of its own, leaving the first as it is
([GitHub Actions](../../launchers/github-actions.md)). A connection that runs as a GitHub account says "Runs as <login>". One with
the same kind, role, size and account as another says "Same as …": one is
enough, so remove or change one. Two on different accounts are not
duplicates: each account has its own usage limit, and one account can review
what the other built. Next to "Runs that did
nothing", **What to change** opens the setting that lowers it.

Next: [How to pause one agent](pause-one-agent.md), or
[Troubleshooting](../troubleshooting.md).

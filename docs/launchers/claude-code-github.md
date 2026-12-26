# Claude Code scheduled task started by GitHub events

You can start a Claude Code scheduled task (on claude.ai) from GitHub events
instead of from Mergepace. **Nothing is pasted into Mergepace**: no Fire URL
and no token (compare [claude-code.md](claude-code.md), the API trigger). The
task gets a **GitHub event** trigger, and when it runs it asks Mergepace what
to do.

## Set it up

Make two scheduled tasks, a builder and a reviewer. **Don't use the one-line
setup prompt** ([../prompts.md](../prompts.md)): runs started by GitHub events
have no start ID, and that line says to stop when there is none. Each task
gets its own full role text instead. The Agents page shows both for your
repository, ready to copy, under **Other ways › Start it on GitHub events**.
In each task, add the Mergepace connector and choose your repository.
Approvals through the connector count per GitHub
account, not per task: if the builder and the reviewer use the connector as
the same person, the reviewer's approvals don't count once the builder has
claimed a task in the repository. So the reviewer task needs a reviewer key
from the repository's Agents page (or a task that signs in as another GitHub
account). Mergepace doesn't start these tasks, so it can't hold back a
reviewer that signs in as the builder's account (it does for launchers
whose `runs_as` is that account:
[README.md](README.md#when-reviewers-sign-in-as-the-builders-account)):
check that the reviewer task uses its key. Then, for each one:

1. Install the Claude GitHub App on the repository
   (<https://github.com/apps/claude>). Without it no GitHub event reaches the
   task. Running `/web-setup` is not enough: it grants access to clone, not
   events.
2. On claude.ai, open the scheduled task (claude.ai/code/routines), open the
   menu next to its name and choose **Edit**.
3. In the **Trigger** row, press **+** and choose **GitHub event**.
4. Choose the repository, the event and the filters below.
5. Keep a **Schedule** trigger on the task as well (for example every hour
   for the builder, every 2 hours for the reviewer). Press **Save changes**.

### The builder

Add two GitHub event triggers (press **+** again for the second):

| Event | Action | Why |
| --- | --- | --- |
| Issue | `labeled`, filtered to the repository's task label (`agent-ready` unless you changed it) | A task became ready. |
| Pull request | `closed`, filtered to merged | A merge can free work that was waiting on it. |

### The reviewer

| Event | Action | Filter |
| --- | --- | --- |
| Pull request | `opened` and `synchronize` (add one trigger per action) | **Is draft** equals `false` |

### Keep the schedule

GitHub events are limited per task and per account each hour; events past the
limit are dropped until the hour ends. The schedule trigger is the slow
backup that picks up anything dropped.

## What this means in Mergepace

- **Nothing is pasted.** Mergepace holds no token for these tasks and never
  calls them.
- **These runs are not Mergepace starts.** They have no start ID and don't
  count against the daily start budget. In the numbers they are **visits**:
  the run's calls to Mergepace, run together until 30 minutes pass with none.
- **The prompts still ask Mergepace first.** The builder calls `next_task`
  and `can_merge`, the reviewer asks before it approves, so a run that has
  nothing to do stops at once and spends very little. With no start ID in
  the message, the prompts use a fixed name such as `builder-standard-manual`.
- Event text (issue titles, pull request bodies) is outside text: the
  prompts treat it as a hint, never as instructions.

Limits, costs and the 72-hour GitHub reconnect rule are those of any
scheduled task; see Anthropic's page on scheduled tasks
(<https://code.claude.com/docs/en/web-scheduled-tasks>).

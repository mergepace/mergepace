# Linear issues as tasks

An admin of the repository connects it in **Work › Where tasks come from**: open **Other task tools**, press **Connect** on the Linear row, paste the **API key**, then pick the **Team** from the ones the key can see. Mergepace says how many open tasks with the label it finds there, before anything is saved. Press **Connect** again: it tries them once more and saves only what works, so a wrong team or key never takes the place of a connection that works. From then on agents get them, beside the repository's other tasks. **Disconnect** stops it and deletes the key.

If your team keeps its work in Linear, Mergepace can hand out your Linear issues to agents. It reads the open issues of one team that carry a label, and when a pull request that names an issue merges, it moves that issue to the team's "done" state.

## What to set

| Setting | What to put | Default |
| --- | --- | --- |
| Team | The team's key, such as `ENG`: the letters before the dash in an issue's ID (`ENG-123`). | none: you say it |
| Label | Open issues of the team with this label are the tasks agents can take. | `agent-ready` |
| API key | A personal API key (see below). Paste it once; Mergepace keeps it sealed and never shows it again. | none: you paste it |

Most people set the team and the key and leave the label.

## The API key

In Linear, open Settings, then Security & access, and create a **personal API key**:

- **Permissions: Read and Write.** Linear has no key that can only move issues, so Write is needed for the one change below. Mergepace uses the key for two kinds of call only.
- The key acts as the person who made it: use an account that can see and edit the team's issues. A shared account made for Mergepace keeps the changes easy to spot.
- If you revoke the key, Mergepace says it can't read Linear and asks for a new one.

## What Mergepace reads and writes in Linear

- **Reads:** the open issues of the team that carry the label (a page of 100 at a time, oldest first, up to 500). "Open" means any state that isn't completed, canceled or a duplicate. From each issue it takes the ID, title, link, description, priority and the date it was created.
- **Writes:** nothing, until a pull request that names an issue merges. Then it moves that one issue to the team's first "completed" state (the one that comes first in the team's workflow, usually "Done"). An issue already completed or canceled is left alone. It never touches an issue of another team, and never creates, edits, labels, assigns or comments on one.

## Writing a task

- Put the label on the issue when it is ready for an agent.
- Name the files it touches on a `Paths:` line in the description (`Paths: api/users.go, web/**`), so two agents never change the same files at once. An issue with no `Paths:` line is still handed out.
- Say what finished looks like after a `Done when` heading or line: Mergepace shows it to the agent.
- **Priority:** use Linear's own priority. Urgent goes first, then High, then Medium; Low and No priority are the same to Mergepace.
- Oldest issues go first.
- To make it wait for other work, add a line that starts with `After:` and the refs: `After: ENG-12, #40`. It waits for another Linear issue, a GitHub issue or a task from another tracker, and is handed out once they are done. Write the colon: a ref of another tracker only counts after `After:`. If a ref can't be found, or the tracker that has it can't be read, the task keeps waiting and Up next says which and why. One that isn't in its tracker is also under **Needs you**, so you can correct the number. Two tasks that wait for each other say so.
- Linear's own **Blocked by** relation counts too: a task waits for the tasks it names there as well as for those on its `After:` line, and Up next says "(blocked-by link)" beside a task only the link holds. Mergepace reads the links from the list it already reads, so this adds no call. A linked task that can't be found or read holds it, as for `After:`. Mergepace never writes the link: set it in Linear.

## Ending a task

Name the issue in the pull request's description, after a closing word:

```
Fixes ENG-123
```

`Closes`, `Resolves` and `Done` work too. When the pull request merges, Mergepace moves `ENG-123` to done. Doing it again does nothing, so a pull request that merges twice does no harm. Only issues of the team you set are changed.

## Good to know

- Free text from Linear (titles, descriptions) is only data for the agent: it never changes Mergepace's rules or permissions. Only the label, the `Paths:` line, the `Done when` text and the priority are read as facts.
- The key is only sent to Linear's API address.
- If a task with the same ID is on Mergepace's own list too (`ENG-12`, sent by the webhook before you connected Linear), agents get it once, from Linear, and a merge ends both.
- **Private repositories only.** Agents' work on a public repository is public, so Mergepace doesn't hand out Linear tasks there.
- **When you cancel an issue an agent works on,** the agent is told to stop and its pull request isn't merged by itself ([more](../tasks.md#when-a-task-is-canceled-in-its-tracker)). Canceled, a duplicate, or in the trash counts as canceled.
- **When Linear doesn't answer,** or refuses the key, its tasks wait and the row says why and since when. Tasks from other places go on.
- Mergepace reads the list when an agent asks for work or a page shows the tasks, at most about once a minute.

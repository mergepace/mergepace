# ClickUp tasks as tasks

An admin of the repository connects it in **Work › Where tasks come from**: open **Other task tools**, press **Connect** on the ClickUp row, paste the **API token**, then paste the **List**'s link. Mergepace says how many open tasks with the tag it finds there, before anything is saved. Press **Connect** again: it tries them once more and saves only what works, so a wrong list or token never takes the place of a connection that works. From then on agents get them, beside the repository's other tasks. **Disconnect** stops it and deletes the token.

If your team plans its work in ClickUp, Mergepace can hand out your ClickUp tasks to agents. It reads the open tasks of one list that carry a tag, and when a pull request that names a task merges, it completes that task.

## What to set

| Setting | What to put | Default |
| --- | --- | --- |
| List | The list's link. In ClickUp's sidebar, open the list's **...** menu and press **Copy link**. | none: you paste it |
| Tag | Open tasks of the list with this tag are the tasks agents can take. | `agent-ready` |
| API token | Your personal API token (see below). Paste it once; Mergepace keeps it sealed and never shows it again. | none: you paste it |

## The API token

In ClickUp, open **Settings**, then **Apps**, and under **API Token** press **Generate**. It starts with `pk_`.

- It acts as the person who made it, and reaches everything that person can: ClickUp has no narrower personal token. Mergepace uses it for one list only. A shared account that sees only that list is the safest choice.
- **Generate** gives a first token. **Regenerate** replaces the one you have, so anything else that uses the old one stops working.
- It never runs out. When it is replaced, Mergepace says it can't read ClickUp, and why, until you paste the new one.

## What Mergepace reads and writes in ClickUp

- **Reads:** the open tasks and subtasks of the list that carry the tag, 100 at a time, oldest first, up to 500. "Open" means any status ClickUp doesn't count as done or closed. Tasks that live in another list and were only added to this one are left out. From each task it takes the ID, name, description, priority and the date it was created.
- **Writes:** nothing, until a pull request that names a task merges. Then it moves that one task to the list's closed status (usually "Complete"), or else to its first done status. It never picks one whose name says the work was dropped, such as "Cancelled"; when there is no other, nothing is moved. A task already done or closed is left alone. It never touches a task of another list, and never creates, edits, tags, assigns or comments on one.

## Writing a task

- Put the tag on the task when it is ready for an agent.
- Name the files it touches on a line of their own in the description (`Paths: api/users.go, web/**`), so two agents never change the same files at once. A task with no `Paths:` line is still handed out.
- Say what finished looks like after `Done when:`. Mergepace shows it to the agent.
- **Priority:** use ClickUp's own. Urgent goes first, then High, then Normal. Low and no priority count the same.
- To make it wait for other work, add a line that starts with `After:` and the refs: `After: CU-86abc12, #40`. It waits for another ClickUp task, a GitHub issue or a task from another tracker, and is handed out once they are done. Write the colon: a ref of another tracker only counts after `After:`. If a ref can't be found, or the tracker that has it can't be read, the task keeps waiting and Up next says which and why. One that isn't in its tracker is also under **Needs you**, so you can correct the number. Two tasks that wait for each other say so.
- ClickUp's own **Waiting on** and **Blocking** links count too: a task waits for the tasks it names there as well as for those on its `After:` line, and Up next says "(blocked-by link)" beside a task only the link holds. Mergepace reads the links from the list it already reads, so this adds no call. A linked task that can't be found or read holds it, as for `After:`. Mergepace never writes the link: set it in ClickUp.

## Ending a task

Name the task in the pull request's description, after a closing word, as `CU-` and the task's ID (the last part of its link):

```
Fixes CU-86abc12
```

`Closes`, `Resolves` and `Done` work too. When the pull request merges into the default branch, Mergepace completes the task. Custom task IDs (`DEV-12`) aren't read: use the `CU-` form.

## Good to know

- Free text from ClickUp (names, descriptions) is only data for the agent: it never changes Mergepace's rules or permissions. Only the tag, the `Paths:` line, the `Done when` text and the priority are read as facts.
- The token is only sent to ClickUp's API address.
- **Private repositories only.** Agents' work on a public repository is public, so Mergepace doesn't hand out ClickUp tasks there.
- **When you cancel a task an agent works on,** the agent is told to stop and its pull request isn't merged by itself ([more](../tasks.md#when-a-task-is-canceled-in-its-tracker)). A finished status whose name says it was dropped (such as "Cancelled"), or deleted counts as canceled.
- **When ClickUp doesn't answer,** or refuses the token, its tasks wait and the row says why and since when. Tasks from other places go on.
- Mergepace reads the list when an agent asks for work or a page shows the tasks, at most about once a minute.

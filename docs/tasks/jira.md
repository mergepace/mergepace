# Jira issues as tasks

An admin of the repository connects it in **Work › Where tasks come from**: open **Other task tools**, press **Connect** on the Jira row, give the site, the account's email and its **API token**, then pick the **Project** from the ones the account can see. Mergepace says how many open tasks with the label it finds there, before anything is saved. Press **Connect** again: it tries them once more and saves only what works, so a wrong project or token never takes the place of a connection that works. From then on agents get them, beside the repository's other tasks. **Disconnect** stops it and deletes the key.

If your team plans in Jira Cloud, Mergepace can hand out your Jira issues to agents. It reads the open issues of one project that carry a label, and when a pull request that names an issue merges, it moves that issue to a "done" status.

## What to set

| Setting | What to put | Default |
| --- | --- | --- |
| Jira site | The address of your Jira site, like `https://acme.atlassian.net`. | none: you say it |
| Account email | The email of the Jira account that made the API token. | none: you say it |
| Project | The project's key, such as `MOB`: the letters before the dash in an issue's key (`MOB-123`). | none: you say it |
| Label | Open issues of the project with this label are the tasks agents can take. | `agent-ready` |
| API token | A Jira API token (see below). Paste it once; Mergepace keeps it sealed and never shows it again. | none: you paste it |

Most people set the site, the email, the project and the token, and leave the label. Jira labels hold no spaces.

## The API token

At id.atlassian.com, open Security, then API tokens, and make one:

- Use an account that can see the project's issues and move them to done. A shared account made for Mergepace keeps the changes easy to spot.
- If you revoke the token, Mergepace says it can't read Jira and asks for a new one.

## What Mergepace reads and writes in Jira

- **Reads:** the open issues of the project that carry the label, oldest first, 100 at a time, up to 500. "Open" means any status outside Jira's "done" category. From each issue it takes the key, summary, description, priority and the date it was created.
- **Writes:** nothing, until a pull request that names an issue merges. Then it moves that one issue with the step its workflow offers to a status in the "done" category (usually "Done", never one that says the work was dropped, such as "Won't do"). An issue that is already done is left alone. It never touches an issue of another project, and never creates, edits, labels, assigns or comments on one.

If an issue's workflow has no step to a done status from where it is, Mergepace says so, with the issue's key, and leaves it as it is. Add a step to done in the project's workflow, or move the issue by hand.

## Writing a task

- Put the label on the issue when it is ready for an agent.
- Name the files it touches on a `Paths:` line in the description (`Paths: api/users.go, web/**`), so two agents never change the same files at once. An issue with no `Paths:` line is still handed out.
- Say what finished looks like after a `Done when` heading or line: Mergepace shows it to the agent.
- **Priority:** use Jira's own priority. Highest goes first, then High. Medium is the priority Jira gives every new issue, so it is normal, the same as Low, Lowest, no priority and a priority with another name.
- Oldest issues go first.
- To make it wait for other work, add a line that starts with `After:` and the refs: `After: MOB-12, #40`. It waits for another Jira issue, a GitHub issue or a task from another tracker, and is handed out once they are done. Write the colon: a ref of another tracker only counts after `After:`. If a ref can't be found, or the tracker that has it can't be read, the task keeps waiting and Up next says which and why. One that isn't in its tracker is also under **Needs you**, so you can correct the number. Two tasks that wait for each other say so.
- Jira's own **is blocked by** link (the *Blocks* link type) counts too: a task waits for the tasks it names there as well as for those on its `After:` line, and Up next says "(blocked-by link)" beside a task only the link holds. Mergepace reads the links from the list it already reads, so this adds no call. A linked task that can't be found or read holds it, as for `After:`. Mergepace never writes the link: set it in Jira.

## Ending a task

Name the issue in the pull request's description, after a closing word:

```
Fixes MOB-123
```

`Closes`, `Resolves` and `Done` work too. When the pull request merges, Mergepace moves `MOB-123` to done. Doing it again does nothing, so a pull request that merges twice does no harm. Only issues of the project you set are changed.

## Good to know

- Free text from Jira (summaries, descriptions) is only data for the agent: it never changes Mergepace's rules or permissions. Only the label, the `Paths:` line, the `Done when` text and the priority are read as facts.
- The token is only sent to your Jira site's address.
- Jira and Linear write issue keys the same way (`MOB-123`). A repository can connect both when their keys differ: each task belongs to the one that lists it.
- **Private repositories only.** Agents' work on a public repository is public, so Mergepace doesn't hand out Jira tasks there.
- **When you cancel an issue an agent works on,** the agent is told to stop and its pull request isn't merged by itself ([more](../tasks.md#when-a-task-is-canceled-in-its-tracker)). A done status or resolution whose name says it was dropped (such as "Won't do"), or deleted counts as canceled.
- **When Jira doesn't answer,** or refuses the token, its tasks wait and the row says why and since when. Tasks from other places go on.

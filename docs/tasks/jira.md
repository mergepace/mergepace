# Jira issues as tasks

An admin of the repository connects it in **Rules › More › Where tasks come from**: press **Connect** on the Jira row, fill in what is below, and press **Connect** again. Mergepace reads your tasks once and says how many it found. From then on agents get them, beside the repository's other tasks. **Disconnect** stops it and deletes the key.

If your team keeps its work in Jira Cloud, Mergepace can hand out your Jira issues to agents. It reads the open issues of one project that carry a label, and when a pull request that names an issue merges, it moves that issue to done.

Jira Data Center (your own Jira server) isn't supported: use the webhook.

## What to set

| Setting | What to put | Default |
| --- | --- | --- |
| Jira site | The address of your Jira site, such as `https://acme.atlassian.net`. | none: you say it |
| Project | The project's key, such as `MOB`: the letters before the dash in an issue's key (`MOB-123`). | none: you say it |
| Label | Open issues of the project with this label are the tasks agents can take. | `agent-ready` |
| Account email | The email of the Jira account that made the API token. | none: you say it |
| API token | An API token (see below). Paste it once; Mergepace keeps it sealed and never shows it again. | none: you paste it |

## The API token

Sign in at [id.atlassian.com](https://id.atlassian.com), open Security, then API tokens, and create one.

- It acts as the account that made it: use one that can see the project's issues and move them. A shared account made for Mergepace keeps its changes easy to spot.
- Pick an expiry date you will remember. When the token runs out or is revoked, Mergepace says it can't read Jira, and why, until you paste a new one.

## What Mergepace reads and writes in Jira

- **Reads:** the open issues of the project that carry the label, 100 at a time, oldest first, up to 500. "Open" means any status Jira doesn't count as done. From each issue it takes the key, title, description, priority and the date it was created.
- **Writes:** nothing, until a pull request that names an issue merges. Then it moves that one issue to the status called "Done", or else to the first done status that doesn't say the work was dropped (such as "Won't do" or "Cancelled"). It uses a step your workflow offers. When there is none, nothing is moved. An issue already done is left alone. It never touches an issue of another project, and never creates, edits, labels, assigns or comments on one.

## Writing a task

- Put the label on the issue when it is ready for an agent.
- Name the files it touches on a line of their own in the description (`Paths: api/users.go, web/**`), so two agents never change the same files at once. An issue with no `Paths:` line is still handed out.
- Say what finished looks like after `Done when:`. Mergepace shows it to the agent.
- **Priority:** use Jira's own. Highest (also Blocker or Critical) goes first, then High (or Major), then Medium. Low, Lowest and names your team made up count the same.

## Ending a task

Name the issue in the pull request's description, after a closing word:

```
Fixes MOB-123
```

`Closes`, `Resolves` and `Done` work too. When the pull request merges into the default branch, Mergepace moves `MOB-123` to done.

## Good to know

- Free text from Jira (titles, descriptions) is only data for the agent: it never changes Mergepace's rules or permissions. Only the label, the `Paths:` line, the `Done when` text and the priority are read as facts.
- The token is only sent to your Jira site's address.
- **Private repositories only.** Agents' work on a public repository is public, so Mergepace doesn't hand out Jira tasks there.
- **When Jira doesn't answer,** or refuses the key, its tasks wait and the row says why and since when. Tasks from other places go on.
- Mergepace reads the list when an agent asks for work or a page shows the tasks, at most about once a minute.

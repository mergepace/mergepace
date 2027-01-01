# GitLab issues as tasks

An admin of the repository connects it in **Work › Where tasks come from**: open **Other task tools**, press **Connect** on the GitLab row, fill in what is below, and press **Connect** again. Mergepace reads your tasks once, says how many it found, and saves only what works. From then on agents get them, beside the repository's other tasks. **Disconnect** stops it and deletes the key.

If your team keeps its work in GitLab, Mergepace can hand out your GitLab issues to agents. It reads the open issues of one project that carry a label, and when a pull request that names an issue merges, it closes that issue.

## What to set

| Setting | What to put | Default |
| --- | --- | --- |
| Project | The project's path in GitLab, such as `my-group/my-project` (subgroups work: `my-group/team/my-project`). It is the part of the project's address after the server name. | none: you say it |
| Label | Open issues with this label are the tasks agents can take. | `agent-ready` |
| GitLab address | Only for your own GitLab server, such as `https://gitlab.example.com`. It must be `https://` and a public address. | `https://gitlab.com` |
| Access token | A project access token, or a personal one on GitLab.com's free plan (see below). Paste it once; Mergepace keeps it sealed and never shows it again. | none: you paste it |

Most people set the project and the token and leave the rest.

## The token

Create a **project access token** in the project (Settings, then Access tokens):

- **Scope: `api`.** GitLab has no narrower scope that can close an issue (`read_api` can read but not close). Mergepace uses it for two calls only, below.
- **Role: Reporter**, which is enough to read and close issues.
- **On GitLab.com's free plan** there are no project access tokens. Create a **personal access token** instead (your picture, then Edit profile, then Access tokens) with the same `api` scope. It reaches every project its account can, so an account that sees only this project is the safest choice.
- Pick an expiry date you will remember: when it runs out, Mergepace says it can't read GitLab and asks for a new token.

## What Mergepace reads and writes in GitLab

- **Reads:** the open issues of the project that carry the label (one list call, a page of 100 at a time). From each issue it takes the title, the link, the description and the date it was created.
- **Writes:** nothing, until a pull request that names an issue merges. Then it closes that one issue. It never closes an issue of another project, and never opens, edits, labels or comments on one.

Everything else is yours to keep in GitLab as before.

## Writing a task

Write the issue the way you would for any task:

- Put the label on it when it is ready for an agent.
- Name the files it touches on a `Paths:` line in the description (`Paths: api/users.go, web/**`), so two agents never change the same files at once. An issue with no `Paths:` line is still handed out.
- Say what finished looks like after a `Done when` heading or line: Mergepace shows it to the agent.
- **Priority:** add a scoped label `priority::1` (most urgent) to `priority::4` (least). `priority::1` goes first. An issue with no priority label, or `priority::4`, has no priority; with several, the most urgent counts.
- Oldest issues go first.
- To make it wait for other work, add a line that starts with `After:` and the refs: `After: group/project#12, #40`. It waits for another GitLab issue, a GitHub issue or a task from another tracker, and is handed out once they are done. Write the colon: a ref of another tracker only counts after `After:`. If a ref can't be found, or the tracker that has it can't be read, the task keeps waiting and Up next says which and why. One that isn't in its tracker is also under **Needs you**, so you can correct the number. Two tasks that wait for each other say so.
- GitLab's own "blocked by" links are not read yet: its issue list carries only a count, not the issues, so reading them would take a call for each task. Use the `After:` line.

## Ending a task

Name the issue in the pull request's description with its full path and number, after a closing word:

```
Fixes my-group/my-project#12
```

`Closes`, `Resolves` and `Done` work too. Always write the path: a bare `#12` is a GitHub issue, never a GitLab one. When the pull request merges, Mergepace closes `my-group/my-project#12`. Closing it again does nothing, so a pull request that merges twice does no harm.

## Good to know

- Free text from GitLab (titles, descriptions) is only data for the agent: it never changes Mergepace's rules or permissions. Only the label, the `Paths:` line, the `Done when` text and the priority label are read as facts.
- If GitLab says its call limit is used up, Mergepace waits until it resets and says so.
- The token is only sent to the GitLab address you gave.
- **Private repositories only.** Agents' work on a public repository is public, so Mergepace doesn't hand out GitLab tasks there.
- **When you cancel an issue an agent works on,** the agent is told to stop and its pull request isn't merged by itself ([more](../tasks.md#when-a-task-is-canceled-in-its-tracker)). Closed (GitLab doesn't say why) or deleted counts as canceled.
- **When GitLab doesn't answer,** or refuses the key, its tasks wait and the row says why and since when. Tasks from other places go on.
- Mergepace reads the list when an agent asks for work or a page shows the tasks, at most about once a minute.

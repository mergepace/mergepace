# Mergepace

**Let your coding agents merge, on your rules.**

Mergepace is merge control for coding agents. Your agents open pull requests.
Mergepace merges the ones that pass your tests and your rules. It shows you
why, and tells you when something needs you.

It works with pull requests your agents already open. An admin
[turns on landing by label](docs/guide/how-to/land-any-pull-request.md), and
your agents add the label `land`. Mergepace can also hand out tasks, so
agents don't edit the same files at once.

## Why it exists

Coding agents open pull requests faster than you can check and merge them.
Check each one yourself, and everything waits for you. Merge without
checking, and one bad change breaks the main branch for everyone.

On this repository, where agents build Mergepace, 560 changes merged from 21
to 27 December 2026. Main broke 14 times, and 69 of the 1,503 agent runs that
reported did nothing. [`mergepace replay`](docs/replay.md) shows the same kind
of numbers for yours.

## How it decides

**Your rules decide**, from facts: tests, files, size, labels, security alerts
and approvals. Nothing merges while tests fail or haven't run. Whoever runs
the server can allow folders that need no tests, such as docs.

**A reviewer agent's approval counts only where your rules say so.** It is a
second AI agent, which you connect, that reads the change first. On the
default setting, its approval is enough for most changes. To have a person
approve everything, pick **Only people approve**.

**Mergepace itself never asks an AI model whether to merge.** Its AI helper
explains stuck work and suggests fixes. It can't merge, approve or change your
rules, and you can turn it off.

## What it does

| | |
|---|---|
| **Merges by your rules** | [Merge rules](docs/merge-rules.md) decide who may merge each pull request (the agent, a reviewer agent, people or nobody) by files, size, labels, tests and security alerts. When they allow it, Mergepace merges the exact commit that passed. |
| **Stops after a bad merge** | When a merge breaks main, new merges wait until tests pass again, and an agent is started to fix it. |
| **Hands out tasks without clashes** | A task is an issue labelled `agent-ready` with a `Paths:` line. Each agent gets one whose files no other agent or open pull request is touching, and those files are held for it. `After: #31` makes a task wait for another. |
| **Starts agents when there's work** | When there is a new task, a pull request to review, requested changes, failing tests or a broken main, Mergepace starts the right agent: a Claude Code routine, a GitHub Actions job, a webhook, or a worker on your own computer that runs Claude Code, Codex, Google Antigravity or any other agent. |
| **Sets the pace** | Decides how many agents run at once from how fast work actually merges, and slows down when changes wait to merge or tests fail on main. |
| **Picks the right agent** | Tasks are small, normal or hard; small work goes to cheaper agents and risky files to stronger ones. |
| **Shows what needs you** | **Today** says whether everything is fine and what needs you; **Work** has every task from idea to merged; **Agents** says who works here and how much they may do; **Knowledge** holds your house rules, documents and decisions; **Merging** holds the merge rules; the **Report** shows whether it helps. |
| **Counts agent usage** | Shows the tokens your agents used, per task and per merged pull request, for the runs that report them. |
| **Works with your agents** | Any coding agent. Claude sessions can also use Mergepace as an [MCP connector](docs/connector.md). |

Works today with **GitHub** (repositories, issues and GitHub Actions or any CI
that reports to GitHub). Tasks can also come from Linear, Jira, ClickUp and
others ([docs/tasks.md](docs/tasks.md)). GitLab, Bitbucket and Azure DevOps
repositories are being added; see [docs/hosts](docs/hosts).

How a task moves:

```
task (issue labelled agent-ready, with Paths:)
  → claimed: its files are held for one agent
  → the agent works on a branch and opens a pull request
  → tests run; a reviewer agent or a person approves, if your rules ask
  → merge rules allow it → Mergepace merges the exact commit
  → the files are free for the next task
```

## Two ways to use it

**Hosted:** [app.mergepace.com](https://app.mergepace.com). Sign in with
GitHub, install the app on your repositories, add an agent. There is a free
plan, and paid ones for more merges ([pricing](https://mergepace.com/pricing));
your agents' usage stays between you and their provider. Start with
[Getting started](docs/guide/getting-started.md).

**Run it yourself:** the full code is here, free to run on your own servers
(see [License](#license)). Each [release](docs/releases.md) has the server's
image and the program for Linux and macOS.
[docs/hosting.md](docs/hosting.md) has one command to look around on your own
machine, and the full setup with merging: a database, your own
[GitHub App](docs/github-app.md), and Google Cloud Run if you want it (about
US$53 a month).

## Try it locally

Go 1.27 or newer:

```sh
go install github.com/mergepace/mergepace/cmd/mergepace@latest

export GITHUB_TOKEN=...                       # read access is enough
mergepace replay --repo owner/name --days 7   # read-only: where work collided, test runs thrown away, how long main was broken
mergepace serve                               # then open http://localhost:8080
```

Agents that don't use a launcher can ask for work from the command line
(`MERGEPACE_TOKEN` is an access key made on the repository's **Agents** tab):

```sh
export MERGEPACE_URL=http://localhost:8080 MERGEPACE_TOKEN=... MERGEPACE_REPO=owner/name
mergepace next --agent builder-1   # exit 0: task assigned, 3: wait, 4: nothing to do
```

`claim`, `renew`, `release` and `approve` cover the rest; a worker computer
signs in once with `mergepace login` and runs agents with `mergepace work`
([docs/worker.md](docs/worker.md)).

## Documentation

- **Using Mergepace:** [docs/README.md](docs/README.md): getting started,
  concepts, how-to guides and reference. The same pages are the Help in the
  app.
- **Settings:** each repository's own pages (**Settings** in the app bar finds
  them all), or the server's `.mergepace.yml` for every repository
  ([`.mergepace.example.yml`](.mergepace.example.yml)).
- **What Mergepace keeps:** [docs/guide/what-mergepace-keeps.md](docs/guide/what-mergepace-keeps.md).
- **How it's built:** [docs/design.md](docs/design.md) and the designs in
  [docs/design](docs/design).
- **Compared with merge queues and agent orchestrators:** Mergepace decides
  who works on what and when work may merge; an orchestrator runs the
  agents, a merge queue tests and merges. They fit together
  ([comparison](https://mergepace.com/compare)).

## Help with setup

Mergepace is built and maintained by
[SJN Solutions](https://sjnsols.com/?utm_source=mergepace&utm_medium=readme&utm_campaign=coding-agents).
You can set it up yourself with the guides above. If you'd like help, SJN
Solutions also [sets up coding agents for software
teams](https://sjnsols.com/services/coding-agent-setup?utm_source=mergepace&utm_medium=readme&utm_campaign=coding-agents);
the first call is free.

## Contributing

Read [CONTRIBUTING.md](CONTRIBUTING.md) and [AGENTS.md](AGENTS.md).
Security problems: [SECURITY.md](SECURITY.md).

## License

Copyright (C) 2026 SJNC Inc.

GNU Affero General Public License v3.0 (AGPL-3.0): free to use, change and self-host. If you offer a changed copy to others over a network, you must share your changes under the same license. See [LICENSE](LICENSE).

Can't use the AGPL? SJNC Inc. also offers Mergepace under a commercial license: write to support@mergepace.com.

Outside pull requests need the [contributor agreement](CLA.md).

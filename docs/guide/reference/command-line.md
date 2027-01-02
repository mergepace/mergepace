# Command line (mergepace)

**Most people need two commands**: `mergepace login` once on a computer,
then `mergepace work` to run your agent when there is work
([worker](../../worker.md)). The rest of this page is for looking things up.

The `mergepace` command runs on your computer, or in a CI job. Run
`mergepace help` for the list, or `mergepace <command> -h` for one
command's flags.

Every command that prints a result also takes `--json` where it's listed,
for scripts. Without it, the answer is plain text.

## Getting set up

Every command prints its own help with `-h` and exits normally.

### login

Signs this computer in to Mergepace in your browser, for the repositories
you pick there. It keeps the access key on this computer.

```sh
mergepace login
```

| Flag | What it does |
|---|---|
| `--server` | The Mergepace server's address. Default: `MERGEPACE_URL`. |
| `--code` | Sign in with a short code from any browser, for a server that has no browser sign-in. |
| `--role` | The role the sign-in page picks for you: `builder`, `reviewer`, `both` or `planner`. You can still change it there. |

If the server can't be reached, `login` names the address it tried and what to check: the address, and that this computer is online. It links the public Help, because the server itself isn't answering.

### logout

Cancels this computer's access key and deletes it from this computer.

```sh
mergepace logout --role builder
```

| Flag | What it does |
|---|---|
| `--role` | `builder`, `reviewer` or `planner`. Needed when more than one is signed in. |
| `--setup` | Which setup to sign out, when this computer has several. Without it, `logout` lists them. Only the one named is signed out. |

### uninstall

Removes Mergepace from this computer: every setup on it (their access keys are cancelled first), the settings folder, the service, the folder the agents worked in and the program in `~/.local/bin`. It lists what it takes away, by setup name, and asks first. The agents' own files (their sign-in and settings) stay. If a key can't be cancelled, nothing is removed: run it again in a minute.

```sh
~/.local/bin/mergepace uninstall
```

| Flag | What it does |
|---|---|
| `--yes` | Don't ask first. Needed without a terminal. |

### setup

Sets this computer up to run agents. Run it once. With `--agent-user`, run it
once as root, with `sudo`, so the agents run as their own users and can't read
this computer's keys (Linux).

```sh
mergepace setup --server https://mergepace.example.com --code BCDF-GHJK
```

| Flag | What it does |
|---|---|
| `--server` | The Mergepace server's address. The line from Mergepace's screen gives it. Default: `MERGEPACE_URL`. |
| `--code` | The setup code from the Agents page. The line to copy there gives it. A new code is always used: on a computer that already runs an agent it adds a setup beside the one there, which stays as it is ([worker](../../worker.md)). Running the same line again starts the setup it made. |
| `--service` | Install the worker as a service that starts with this computer: a systemd user unit on Linux, a launchd agent on macOS. |
| `--agent-user` | Run the agents as separate users: `<user>-builder`, `<user>-reviewer` and `<user>-planner`. Run once as root, with `sudo`, from the worker's account. |
| `--worker` | With `--agent-user`: the account that runs the worker, when it isn't the one that ran `sudo` (for example when building an image as root). |

```sh
sudo "$(command -v mergepace)" setup --agent-user <name>
```

## Running agents

### work

Runs an agent on this computer, only when there is work. Mergepace starts
it when a task is ready, or on a timer with `--poll`.

```sh
mergepace work --agent claude --tiers light,standard,strong
```

| Flag | What it does |
|---|---|
| `--agent` | `claude`, `codex`, `opencode`, `antigravity`, or any command. The command gets the task on its standard input. Default: the agent set in `work.json`, or else the one installed on this computer. |
| `--role` | `builder`, `reviewer` or `planner`: serve only that signed-in role. Without it, the worker serves every role signed in on this computer. |
| `--tiers` | The tiers to serve with the agent's presets, for example `light,standard,strong`. Default: `standard`. |
| `--light`, `--standard`, `--strong` | Agent arguments for that tier, in place of the agent's preset. Setting `--light` or `--strong` also serves that tier. |
| `--agent-args` | Replaces the agent's headless defaults: the options that let it edit files and run commands without asking. |
| `--args` | Extra agent arguments for every run, after the defaults and the tier's. |
| `--print` | Show what runs on each tier, the agent's defaults and how to install it, then exit. |
| `--json` | With `--print`: answer in JSON, for scripts. It adds whether this computer's keys work for the server in `MERGEPACE_URL`. |
| `--once` | One pass, then exit. |
| `--every` | How often to ask for work, with `--poll`. Default: `1m`. |
| `--poll` | Ask for work every `--every`, instead of waiting for Mergepace to start this worker. |
| `--slots` | How many starts run at once, from 1 to 8. Default: 1. |
| `--name` | The agent's name. Default: `worker-` and this computer's name, with the setup's name after it for every setup but the first. |
| `--setup` | Which setup to start, when this computer has several (one window each). Without it, at a terminal `work` lists them; without a terminal it starts the first one. |
| `--repo` | Only this repository of the access key. |
| `--settings` | A settings file for these flags (default: `work.json` beside the access keys). Flags you give win over it. |
| `--dir` | Where each start's fresh folder is made. Default: `mergepace/work` in your cache folder. |
| `--clone` | Clone each repository into the start's folder from this address, with `{repo}` standing for `owner/name`, for example `https://git.example.com/{repo}.git`. Default: an empty folder, and the agent fetches the code itself. |
| `--open-pr` | For agents that can't open pull requests: after each builder run that changed something, commit it, push a branch with the run's GitHub access (below), then run this command to open the pull request. Needs `--clone`. See [docs/agents](../../agents/). |
| `--max-minutes` | Stop the agent and exit after this many minutes. `0` means no limit. Useful as a CI job's time limit. |

**GitHub access.** When Mergepace runs as a GitHub App, a builder needs no
GitHub sign-in on this computer: each run gets access to its one repository
from Mergepace that can only push branches. Git asks Mergepace for a fresh
token whenever it needs one, so pushing works however long the run is, and
nothing is saved in your git settings or on disk. Each token stops working
within an hour. No token from Mergepace can open a pull request: a builder
that pushed gives its claim back with the branch (`release_claim` with
`pushed_branch`), and with `handoff.open_pull_request` on, Mergepace opens
the pull request itself. `--open-pr` still opens it with this computer's
own sign-in. The run's start text says how to hand the rest to Mergepace
with `release_claim` (a question, an "After:" line, a fix for a broken
main), which Mergepace writes as its App with `handoff.open_pull_request`
on. Pushing access can still push to, delete or tag any branch GitHub
doesn't protect, and start workflows that a push or `repository_dispatch`
triggers, so protect your branches and tags with rulesets. Without a GitHub App, the run uses this computer's own git
sign-in, as before.

Before a builder waits for work, `mergepace work` checks that a run can reach
each of its repositories: with Mergepace's access, or without a GitHub App,
the `--clone` address with this computer's sign-in. A repository it can't
reach gets no work, and the worker says what to fix, so a builder that
couldn't push never takes tasks and gives them back.

**Agent access to Mergepace.** Before it takes work, and then once a day,
`mergepace work` asks the agent to call one read-only Mergepace tool
(`repo_status`). If the agent is refused, the worker takes no work and
prints what to allow. For Claude Code, add `mcp__claude_ai_mergepace` under
`permissions.allow` in `~/.claude/settings.json`. While the check fails, the
worker checks again every 15 minutes. A run that ends with a refused
Mergepace tool also stops new work until the check passes, and its task
goes back without counting as a try.

### Which repository

`next`, `claim`, `approve`, `can-merge`, `task`, `usage`, `status` and `leases`
take the repository from `--repo`, else `MERGEPACE_REPO`. With an
access key for one repository in `MERGEPACE_TOKEN` (made on the repository's
Agents page, or the start key a run gets), you can leave both out: the
repository is read from the key. If `--repo` or `MERGEPACE_REPO` names
another repository than the key, the command sends it as given and Mergepace
decides: a key made before the repository was renamed still works for its new
name. If Mergepace refuses, `next`, `claim`, `approve` and `can-merge` say what
to do next; `task`, `usage` and `status` print Mergepace's refusal as it is.
For example:

```
This access key works only on acme/old. This access key was made for acme/old: leave out --repo to use that, or make a new key for acme/new on the repository's Agents tab.
```

`mergepace work` in CI reads the repository from the key in `MERGEPACE_TOKEN` the same way.

A computer's key from `mergepace login` and the server-wide key aren't for
one repository, so with those say which with `--repo`.

### prompttest

Puts an agent in a made-up situation and reports what it did, so you can see whether a role text change makes an agent act differently. It starts real agent runs that use your own agent plan, and it says how many before it starts and waits for a yes. Nothing touches a real repository or server. How it works and how to add a case: [Prompt tests](../../prompt-tests.md).

```sh
mergepace prompttest --agent claude
```

| Flag | What it does |
|---|---|
| `--agent` | The agent to test (required): the same names as `mergepace work --agent`. It runs with that agent's own headless defaults. |
| `--runs` | How many times to run each case. Default: 3. |
| `--case` | Run only this case: `reviewer-bug`, `reviewer-clean` or `builder-simple`. Default: all three. |
| `--texts` | A folder with other role texts, `reviewer.txt` and `builder.txt`, to try in place of Mergepace's own. Run it once without and once with, to compare. |
| `--timeout` | The longest one run may take. A run over it is stopped and counts as failed. Default: 15 minutes. |
| `--yes` | Start without asking first. |
| `--json` | Print the report as JSON. |

The report gives, for each case, how many runs passed, what failed in one line, the time, the tokens and the cost when the agent's output has them, then the cost of all runs together. A cost is the agent's own estimate, not money charged (on an agent plan nothing extra is charged). When only some runs gave one, the line says how many ("from 2 of 3 runs"); when none did, it says so and never shows 0. Costs in different currencies are never added together. It names the agent, the model when known, and the version of the role text.

### start-info

Prints the instructions of a run Mergepace started, for agents that use the
command line instead of the MCP tools. It asks with the run's start key
(`MERGEPACE_TOKEN`); each start answers only its own run.

```sh
mergepace start-info s-7f3c01a9b2
```

The start ID comes from the end of the message that started the run.
Default: `MERGEPACE_START_ID` (the worker sets it).

`--end done` is the run's last call: its work is finished, and its place is
free at once. `--end no_code` says that it can't open the repository's code:
Mergepace stops its connection and says what to fix.

| Flag | What it does |
|---|---|
| `--repo` | The repository as `owner/name`, only needed when several of yours have this start ID. Default: `MERGEPACE_REPO`. |
| `--json` | Print the server's JSON answer (repository, role, why it was started, and the instructions). |

### next

Asks for your next task. Prints the task, its files, a claim ID and the branch to work on (`Branch: fix/3331-approved-prs-unmerged`), then the rules for agents that apply (each with its title and where it comes from: read them and follow them). Tasks that were passed over are listed under `Skipped:` with the reason each gives (files busy, waiting for another task, review rounds, too big). With `--json` the rules are in the answer's `rules` list.

```sh
mergepace next --repo acme/app --agent builder-1
```

| Flag | What it does |
|---|---|
| `--repo` | The repository as `owner/name`. Default: `MERGEPACE_REPO`, then the repository of the access key in `MERGEPACE_TOKEN` (see [Which repository](#which-repository)). |
| `--agent` | A name for this agent, different for each agent running at the same time. Default: `MERGEPACE_AGENT`. |
| `--json` | Print the server's JSON answer. |

Exit codes: `0` a task was assigned, `3` wait (try again after the next merge),
`4` nothing to do, `5` the files are busy.

### claim

Claims files for a task you chose yourself. Like `next`, it prints the rules
for agents and the `Skipped:` list.

```sh
mergepace claim --repo acme/app --task "#42" --paths "api/**,web/src/app.ts" --agent builder-1
```

| Flag | What it does |
|---|---|
| `--repo` | The repository as `owner/name`. Default: `MERGEPACE_REPO`, then the repository of the access key in `MERGEPACE_TOKEN` (see [Which repository](#which-repository)). |
| `--agent` | This agent's name. Default: `MERGEPACE_AGENT`. |
| `--task` | A task name or issue, for example `#12`. |
| `--paths` | Comma-separated files or globs, for example `api/**,web/src/app.ts`. |
| `--json` | Print the server's JSON answer. |

Exit codes are the same as for `next`.

### add-files

Adds files your task needs beyond its own to a claim you hold, so you don't have to ask first. Call it once with the full list, before you change them. It does what the `add_files` tool does.

```sh
mergepace add-files --lease ee3d43c81fb7a8d6 --paths web/app.ts,web/style.css --why "the style changes too"
```

| Flag | What it does |
|---|---|
| `--lease` | The claim ID from `next` or `claim`. |
| `--paths` | The files to add, separated by commas (1 to 200). Name files rather than globs. |
| `--why` | One line saying why. Optional. |
| `--json` | Print the server's JSON answer. |

It prints the files added and the files you hold now. Exit codes: `0` every file was added; `3` some are in progress elsewhere (wait for that work, or ask on the task); `5` some are risky files or agent rules that only a person can allow (ask on the task).

### renew

Extends a claim, so it doesn't end while you work on it.

```sh
mergepace renew --lease ee3d43c81fb7a8d6
```

| Flag | What it does |
|---|---|
| `--lease` | The claim ID from `next` or `claim`. |

### release

Gives a claim back: after you open or update a pull request for its task, or when you stop without one.

```sh
mergepace release --lease ee3d43c81fb7a8d6
```

| Flag | What it does |
|---|---|
| `--lease` | The claim ID from `next` or `claim`. |
| `--no-docs-needed` | For a docs task whose docs need no change: one line saying why. Mergepace closes the task. |
| `--pushed-branch` | When you pushed the work but couldn't open the pull request: the branch you pushed. Mergepace keeps it with the task, and with `handoff.open_pull_request` on opens the pull request. `--why` adds one line saying why. |
| `--question` | A question you can't ask on the task yourself, one line: Mergepace asks it on the task's issue and adds the question label (needs `handoff.open_pull_request` on). |
| `--after` | The task this one waits for, as `#N`, when you can't edit the issue yourself: Mergepace adds the "After: #N" line (needs `handoff.open_pull_request` on). |

### approve

Approves a pull request as a reviewer agent, for the commit you reviewed.
Only a reviewer session uses it; builders can't approve.

If the approval adds no reviewer (this name already approved this commit, it
counts as one reviewer with an earlier approval, or it doesn't count now, for
example because this session claimed a task here), it prints "This approval
adds no reviewer: …" with why and what's needed next, instead of "Approved
pull request …".

If the approval wasn't recorded (for example your run reached its most reviews
per run), the command prints why and exits with an error instead of "Approved
pull request …": don't count that review, and stop if it says the run is at its
limit.

```sh
mergepace approve --repo acme/app --pr 123 --head <full commit SHA> --agent reviewer-1
```

| Flag | What it does |
|---|---|
| `--repo` | The repository as `owner/name`. Default: `MERGEPACE_REPO`, then the repository of the access key in `MERGEPACE_TOKEN` (see [Which repository](#which-repository)). |
| `--pr` | The pull request number. |
| `--head` | The commit SHA you reviewed: the pull request's latest, in full. |
| `--agent` | This reviewer agent's name, different from every builder's. Default: `MERGEPACE_AGENT`. |
| `--principle` | Your answer to a principle you checked: `<id>=pass` or `<id>=fail:<reason>`, for example `--principle repo:p2=pass --principle repo:p3=fail:no test for the new flag`. Repeat it for each principle; they are sent in order, with the approval, as `approve_pr`'s `principles`. A value that isn't in this form is refused before anything is sent. Without it, the approval carries no answers. |

### can-merge

Asks whether a pull request may be merged now, under the merge rules.

```sh
mergepace can-merge --repo acme/app --pr 123
```

| Flag | What it does |
|---|---|
| `--repo` | The repository as `owner/name`. Default: `MERGEPACE_REPO`, then the repository of the access key in `MERGEPACE_TOKEN` (see [Which repository](#which-repository)). |
| `--pr` | The pull request number. |
| `--agent` | This agent's name, optional. Default: `MERGEPACE_AGENT`. |
| `--json` | Print the server's JSON answer. |

Exit codes: `0` yes, `3` not yet.

### report-checks

Reports the checks you ran on a pull request's commit, as the `report_checks` tool does. Use it when your agent has no Mergepace tools.

```sh
mergepace report-checks --repo acme/app --pr 123 --check "go test=passed" --check "e2e=skipped: no browser here"
```

| Flag | What it does |
|---|---|
| `--repo` | The repository as `owner/name`. Default: `MERGEPACE_REPO`, then the repository of the access key in `MERGEPACE_TOKEN` (see [Which repository](#which-repository)). |
| `--pr` | The pull request number. |
| `--head` | The commit the checks ran on. Default: this folder's `HEAD`. |
| `--check` | A check you ran, as `name=result` or `"name=result: summary"`, where the result is `passed`, `failed` or `skipped` (a check you couldn't run here). Repeat it for each check. |
| `--agent` | This agent's name. Default: `MERGEPACE_AGENT`. |

### task

Adds, changes and removes tasks on Mergepace's own list (see
[Mergepace's list](../../tasks.md#mergepaces-list)). It needs an access key
made for the repository in `MERGEPACE_TOKEN`: the server-wide key can't
change tasks.

```sh
mergepace task add --title "Fix the login page" --paths web/** --done-when "Login works on mobile"
mergepace task add --title "Export as CSV" --what "Teams want to share the list." --after LIN-482 --how-to-check "go test ./api"
mergepace task edit --ref mp-7f3c1a --priority 2
mergepace task remove --ref mp-7f3c1a
```

- `add` adds the task and prints its ref. Leave out `--ref` and Mergepace
  makes one (`mp-7f3c1a`); give your own (`LIN-482`) to find it again. Adding
  the same `--ref` again replaces the open task with what you send; a done
  task stays as it is.
- `edit` changes only the flags you give. An empty value clears it, for
  example `--url ""`.
- `remove` removes an open task.

| Flag | What it does |
|---|---|
| `--repo` | The repository as `owner/name`. Default: `MERGEPACE_REPO`, then the repository of the access key in `MERGEPACE_TOKEN` (see [Which repository](#which-repository)). |
| `--ref` | The task's ref: your own ID, or the one Mergepace printed. Needed for `edit` and `remove`. |
| `--title` | A few words saying what the task is. Needed for `add`. |
| `--url` | A link to the task's text, starting with `http://` or `https://`. Optional. |
| `--paths` | The files or globs the task may change, comma-separated, for example `web/**,api/users.go`. |
| `--done-when` | What must be true for the task to be done. |
| `--priority` | `0` to `3`, higher goes first (`3` is urgent). Default: `0`. |
| `--what` | What and why, in 1 to 3 sentences. Optional. |
| `--after` | The refs of the tasks it waits for, comma-separated, for example `LIN-482,#12`. It isn't handed out while one is open. Optional. |
| `--how-to-check` | The command or steps that show it works. Optional: a suggestion, never in place of the repository's own checks. |
| `--not-in-task` | What a builder could wrongly add. Optional. |
| `--design` | The design sections or references it follows, on one line. Optional. |
| `--agent` | Who makes the change, for the activity log. Optional. Default: `MERGEPACE_AGENT`. |
| `--json` | Print the server's JSON answer. |

Exit codes: `0` done, `1` Mergepace refused it or couldn't be reached (the
message says why and what to do), `2` a mistake in the command.

### usage

Sends what a `codex exec --json` run used, read from standard input.

```sh
mergepace usage codex --repo acme/app < events.jsonl
```

| Flag | What it does |
|---|---|
| `--repo` | The repository. Default: `MERGEPACE_REPO`, then the repository of the access key in `MERGEPACE_TOKEN`. |
| `--start` | The run's start ID, when Mergepace started it. Default: `MERGEPACE_START_ID`. |
| `--agent` | The agent's name. Default: `MERGEPACE_AGENT`. |

## Looking at the repository

### status

Shows how the repository is doing now: agents at work, and why.

```sh
mergepace status --repo acme/app
```

| Flag | What it does |
|---|---|
| `--repo` | The repository as `owner/name`. Default: `MERGEPACE_REPO`, then the repository of the access key in `MERGEPACE_TOKEN` (see [Which repository](#which-repository)). |
| `--json` | Print the server's JSON answer. |

### leases

Shows who holds which files, and until when.

```sh
mergepace leases --repo acme/app
```

| Flag | What it does |
|---|---|
| `--repo` | The repository as `owner/name`. Default: `MERGEPACE_REPO`, then the repository of the access key in `MERGEPACE_TOKEN` (see [Which repository](#which-repository)). |
| `--json` | Print the server's JSON answer. |

### replay

Reads a repository's recent pull requests and CI runs, and reports where work
collided, where CI time was thrown away, and how long the default branch stayed
broken. On GitHub it needs a token with read access in `GITHUB_TOKEN` (or
`GH_TOKEN`). It only reads: nothing is changed, and no server is needed.

```sh
mergepace replay --repo acme/app --days 14
mergepace replay --host gitlab --repo group/subgroup/app
mergepace replay --host bitbucket --repo workspace/app
mergepace replay --host azuredevops --host-url https://dev.azure.com/acme --repo acme/project/app
```

| Flag | What it does |
|---|---|
| `--repo` | The repository. Required. `owner/name`; on GitLab, `group/subgroup/name`; on Azure DevOps, `organization/project/name`. |
| `--host` | Where the repository is: `github` (the default), `gitlab`, `bitbucket` or `azuredevops`. |
| `--host-url` | The address of your company's own GitLab or Azure DevOps server, for example `https://gitlab.example.com`. Default for GitLab: `https://gitlab.com`. Azure DevOps always needs it, ending with your organization. For GitHub Enterprise, set `GITHUB_API_URL` instead. Bitbucket Cloud has no server of your own, so leave it out. |
| `--days` | How many days to look back, from 1 to 30. Default: 7. |
| `--json` | Print JSON instead of text. |
| `--config` | The settings file. Default: `.mergepace.yml`. |

The token for each host is read from the environment:

| Host | Variable | Without it |
|---|---|---|
| GitHub | `GITHUB_TOKEN` (or `GH_TOKEN`) | Works on public repositories, at 60 calls an hour. |
| GitLab | `GITLAB_TOKEN` | Works on public projects. |
| Bitbucket | `BITBUCKET_TOKEN` | Works on public repositories, with a low limit. |
| Azure DevOps | `AZURE_DEVOPS_TOKEN` (a personal access token) | Stops: Azure DevOps always needs one. |

If the host refuses or can't find the repository, `replay` says which variable
to check. If a rate limit is reached, it says until when. Without a token the
limits are lowest, so it tells you to set the variable; with one, run it again
once the limit resets, or with fewer `--days`. More on each host: `docs/hosts/`.

### ci

The first step in a CI job. It skips runs that a newer push replaces, so
CI doesn't test old commits.

```yaml
- id: gate
  run: mergepace ci
```

On GitHub Actions, run the next steps only when `steps.gate.outputs.run`
isn't `false`. Use `--strict` on other CI systems, and treat exit code `3` as
"skip". [The full example](../../ci.md) shows the whole file.

| Flag | What it does |
|---|---|
| `--settle` | Seconds to wait before checking. Default: `ci.settle_seconds` in the settings file, which is 120. |
| `--strict` | Exit `3` instead of `0` when the run should be skipped. |
| `--config` | The settings file. Default: `.mergepace.yml`. |
| `--repo` | The repository. Default: the CI's own repository. |
| `--branch` | The branch being tested. Default: from the CI environment. |
| `--sha` | The commit being tested. Default: from the CI environment. |

### sim

Runs a simulation against a fake code host and fake CI, to see how many
agents a repository can take. See [the simulator notes](../../simulator.md).

```sh
mergepace sim --agents 10 --repos 1 --hours 8
```

| Flag | What it does |
|---|---|
| `--agents` | Agents that can run at once, spread over the repositories. |
| `--repos` | Repositories. |
| `--orgs` | Owners the repositories are spread over. |
| `--hours` | Simulated hours, up to 168. |
| `--step` | How far the simulated clock moves each round. |
| `--task-time` | How long a builder takes for a task. |
| `--review-time` | How long a reviewer takes for a review. |
| `--agent-fail` | Share of agent runs that end without their work, from 0 to 1. |
| `--tasks-per-run` | Tasks a builder takes before it stops. |
| `--min-agents` | Each repository's fewest agents. Above `1`, builders start a minute apart until that many work. |
| `--host-limit-rate` | Share of agent runs stopped by the code host's limit, from 0 to 1. The report says how many were ("stopped by the code host's limit"). |
| `--host-limit-reset` | How long after such a run the limit resets, e.g. `30m`. |
| `--workers` | Start the agents through waiting workers (as `mergepace work` does) instead of launchers: this many worker keys per repository and role. 0 (the default) uses launchers. |
| `--host-limit-account` | With `--workers`: a run the code host's limit stopped holds every worker key of its repository, not only its own. |
| `--org-agents` | Agents for each organization, e.g. `1000,5`: the first is the noisy one. Replaces `--agents`, `--repos` and `--orgs`. Off by default. |
| `--org-calls` | With `--org-agents`: the most calls a minute the first organization may make (0: the default). |
| `--ci-time` | How long one CI run takes. |
| `--runners` | CI runs at once per repository. `0` means no limit. |
| `--ci-fail` | Share of pushes whose CI fails until fixed, from 0 to 1. |
| `--flaky` | Share of CI runs that fail and would pass again, from 0 to 1. |
| `--hourly-limit` | Code host calls an hour per owner. `0` means no limit. |
| `--writes-per-minute` | Code host writes a minute per owner. `0` means no limit. |
| `--writes-per-hour` | Code host writes an hour per owner. `0` means no limit. |
| `--json` | Print JSON instead of text. |
| `--log` | Print the server's and the dispatcher's log to standard error. |

### smoke

Checks, against a running server, that a reviewer run gets an approval key
and that the key works. Run it by hand after each deploy.

```sh
export MERGEPACE_URL=https://mergepace.example.com
export MERGEPACE_TOKEN=<the server-wide access key>
mergepace smoke --repo acme/test-app --pr 12
```

It needs a **test repository** with:

- an open **test pull request** whose merge rules ask for a reviewer agent
  (the check can't show an approval counts when the rules already allow the
  merge). Pick one Mergepace won't merge afterwards: an open pull request
  a person opened (not a draft), with passing checks. Mergepace only merges
  agents' pull requests on its own, so it stays open; once the approval
  counts, Mergepace could merge an agent's pull request. Don't pick a draft
  or one with failing checks: the rules never let it merge, so they never
  ask for a reviewer and the check stops at its last step;
- a **test launcher** that starts reviewers (a webhook that goes nowhere is
  enough) and runs as an account (its "runs as"): the account you sign in
  with below.

It signs in the way Claude does. It prints a link: open it, sign in as that
account and press **Allow**. It then starts a reviewer through the launcher,
asks `start_info` for it, checks an approval key comes back, approves the
pull request's latest commit with that key, and checks `can_merge` counts it.
It prints one line per step. The exit code is 0 when every step passed and 1
when one failed; the line says which step and what to do next.

The server-wide access key only starts the test run. Everything else goes
through your sign-in, so the key never acts as a person. The sign-in is kept
in memory only and dropped at the end. The approval stays on the test pull
request.

| Flag | What it does |
|---|---|
| `--repo` | The test repository, as `owner/name` (default: `MERGEPACE_REPO`). |
| `--pr` | The number of the open test pull request. |
| `--launcher` | The test launcher's ID. Leave it out when the repository has one reviewer launcher that runs as an account. |

## Running the server

### serve

Starts the web app and the API. Whoever runs a Mergepace server sets it up;
the setup is in [hosting](../../hosting.md).

```sh
mergepace serve --addr 127.0.0.1:8080
```

| Flag | What it does |
|---|---|
| `--addr` | The address to listen on. Default: `ADDR`, else `:PORT`, else `127.0.0.1:8080` (this computer only). |
| `--config` | The settings file. Default: `.mergepace.yml`. |
| `--state` | A file that keeps agent claims across restarts. Only used without a database. Default: `MERGEPACE_STATE`, else memory only. `--state ""` means no file, even when `MERGEPACE_STATE` is set. |

## Other

### version

Prints the version of `mergepace`.

```sh
mergepace version
```

### help

Prints the list of commands, with a short line for each.

```sh
mergepace help
```

Next: [Settings file](settings-file.md) and
[Agent tools and API](agent-tools-and-api.md).

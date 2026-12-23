# Replay

`mergepace replay` reads a repository's last days of pull requests and CI
runs and reports where work collided, CI time that was thrown
away, how long main stayed red, and what you can change. The web
page `/` runs the same report.

```sh
./mergepace replay --repo owner/name --days 7          # 1 to 30 days
./mergepace replay --repo owner/name --days 7 --json   # JSON instead of text
```

## GitLab, Bitbucket and Azure DevOps

Replay also reads a repository on another host. It is the first part of
Mergepace that works there: it needs no server, changes nothing and prints
the same report.

```sh
./mergepace replay --host gitlab --repo group/app
./mergepace replay --host gitlab --host-url https://gitlab.example.com --repo group/sub/app
./mergepace replay --host bitbucket --repo workspace/app
./mergepace replay --host azuredevops --repo organization/project/repository
```

A public project on GitLab or Bitbucket needs no token. For a private one,
set `GITLAB_TOKEN` (with `read_api`) or `BITBUCKET_TOKEN`; Azure DevOps
always needs `AZURE_DEVOPS_EXT_PAT`. Bitbucket allows few calls without a
token, so set one for a busy repository. The token goes only to that host.

The report says "pull requests" for GitLab's merge requests, and "CI runs"
for pipelines. All of a GitLab project's pipelines count as one workflow,
unless they have a name of their own (`workflow: name`), and so do all of a
Bitbucket repository's.

## Settings

It reads `.mergepace.yml` (or the file named with `--config`) for the
agent branch prefixes and accounts.

The page's report also downloads as JSON at
`/r/{owner}/{name}/report.json?days=N`, where `N` is 3, 7, 14 or 30 (any
other value, or none, is 7).

## How long main was red

The report gives two numbers for main's tests (in the JSON, in hours):

- `default_branch_failing_hours`: how long main's tests failed after a
  merge broke them, from the merge that broke the tests on main to the next
  passing run. Time several workflows share counts once. This is the number
  the screens that count merges that broke main show (What to change,
  Wasted work, Today's This week). A
  failing run counts as a merge breaking main when a pull request merged
  after the previous run on main and by the time the failing run started; a
  merge while main was already red doesn't count.
- `red_default_branch_hours`: all the time main was red, merge or not: each
  workflow's stretches from a failed run to its next passing run, added up
  (`red_default_branch` lists them).

The text report says the first, then the second.

## Same-file overlap

The report's `same_file_times` (in the JSON, `same_file_times`) counts pairs
of agent pull requests that were open at the same time and changed at least
one same file. Generated files are left out. A pair counts once, however many
files it shares, so two pull requests that both touch five files count as one.

## Which pull requests count as agents'

A pull request counts as an agent's ("agent pull requests" in the report)
when it comes from the repository itself and either:

- its branch starts with an agent branch prefix (`agents.branch_prefixes`,
  by default `claude/`, `codex/`, `copilot/`, `cursor/` and `agent/`), or
- it was opened by an account in `agents.authors` (any letter case), or by
  an app's bot (`…[bot]`) other than Dependabot.

A pull request from a fork never counts, whatever its branch or author:
anyone can name a branch `claude/x` in their own fork. When the data
doesn't say which repositories a pull request comes from and goes to (its
head and base repositories are missing, as in older saved data or from a
git host that leaves them out), it counts as a fork: such a pull request is
never counted as an agent's, so a replay of that data reports no agent pull
requests. Read the history again from GitHub to count them.

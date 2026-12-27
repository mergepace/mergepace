# Start event launcher (CI workflow)

A start event launcher lets Mergepace start an agent in your own CI. When
Mergepace wants an agent, it starts one workflow in the repository, through
the code host it is already connected to. That workflow runs your agent.
Mergepace keeps no agent secret for it: the agent's sign-in (for example
a token made with `claude setup-token`) stays in your CI's secrets.

Its kind is `code_host_event`. Today the code host is GitHub (Actions, with
`workflow_dispatch`); GitLab and Gitea/Forgejo come later.

Design: [docs/design/launch](../design/launch/README.md), "Start event for CI".

## Turn it on

It writes to your repository's CI, so it is off until you turn it on in two
places:

1. **The repository:** in `.mergepace.yml` on its default branch,

   ```yaml
   launch:
     start_event: true
   ```

   That is enough: the server's own settings file doesn't need it (a server
   can still turn it on there for every repository). Only the exact value
   `true` turns it on; a file Mergepace can't read or parse counts as off.
   Mergepace sees a change to the file as soon as it is pushed.

   While it is off, the launcher can't be added, and a launcher added
   earlier starts nothing ("The start event is off for acme/app. Turn it on
   in .mergepace.yml …").
2. **The GitHub App** needs the **Actions: read and write** permission.
   Read what it allows first: [github-app.md](../github-app.md), "Starting
   workflows (optional)".

Then add the workflow file (below) to the default branch, and an admin adds
the launcher with the file's name. On GitHub, the Agents page's **In my
CI** does both for you: it opens the file filled in, and adds the launcher
by itself once the file is merged ([github-actions.md](github-actions.md)).
By hand:

```sh
curl -X POST https://mergepace.example.com/api/v1/launchers \
  -H "Authorization: Bearer $MERGEPACE_API_TOKEN" \
  -d '{"repo":"acme/app","kind":"code_host_event","roles":["builder"],"tier":"strong","workflow":"mergepace.yml"}'
```

- `workflow` is the file's name only (`mergepace.yml`), not its path: it
  must be in `.github/workflows/` on the default branch. Mergepace checks
  that it is there before it saves the launcher; if not, it answers 422
  "The workflow mergepace.yml isn't on acme/app's default branch. Add it
  there first …". Only letters, digits, `.`, `_` and `-`, ending in `.yml`
  or `.yaml`.
- Leave `secret` out: this kind has none, and the answer shows none.
- One launcher starts one role. For builders and reviewers, add two
  launchers (one workflow file each, or the same file twice).

The launcher list shows the file as `workflow`.

## What Mergepace does

For each start, Mergepace makes one call:
`POST /repos/{owner}/{repo}/actions/workflows/{file}/dispatches` on the
repository's default branch, asking GitHub for the run's details
(`return_run_details`). It sends three inputs:

| Input | Example | What it is |
| --- | --- | --- |
| `role` | `builder` | `builder`, `reviewer`, `planner` or `improver` (`qa` is started after a deploy or once a day, see [the QA tester's guide](../qa.md); `security` is started by Mergepace itself, see [the security reviewer's guide](../security-reviewer.md); `triage` is started when someone without write access opens an issue, only through a launcher whose only role is `triage`, see [the triage agent's guide](../triage.md); give it a read-only credential; `recovery` is started by a recovery check through the connection a repository picked, see [the settings file](../guide/reference/settings-file.md#recovery): a `role` input that lists the roles it allows must allow it) |
| `start_id` | `s-7f3c01a9b2` | the start ID: the agent ends its name with it |
| `reason` | `There's a free task in acme/app …` | Mergepace's own words, one line, at most 300 bytes; never an issue title or other outside text |

Mergepace saves the **run ID** GitHub answers with on the start's record.
CI sign-in with the job's identity token checks that a job belongs to that
run, so a run someone starts by hand gets no key.

That is the only write a start makes. The one other Actions call Mergepace
makes for this launcher is a cancel, only when someone presses **Stop this
run** (below). Mergepace makes no re-runs or deletes of a launcher's runs; a
test in `internal/github` enforces it.

What a start's result means:

- `sent`: GitHub started the workflow (with its run ID; an older GitHub
  Enterprise server that gives no run ID still counts as sent).
- `limited`: GitHub answered with its rate limit; Mergepace waits what it
  asked for (an hour if it didn't say, at most a day).
- `failed`: GitHub refused it. The detail says what to check: the App's
  Actions permission (403), the file on the default branch (404), the
  workflow's inputs (422).
- `pending`: no answer after the request was sent; the workflow may have
  started.

Everything else is as for the other kinds ([README.md](README.md)): the
start ID and start record, the 10-minute call-in rule (3 silent starts in a
row mark the launcher broken), the daily start budget and the dispatcher's
hourly cap per launcher. GitHub publishes no hourly limit for starting one
workflow, so the kind adds none of its own.

## Stop this run

**Stop this run** on the Agents page ([README.md](README.md#stopping-one-run))
also ends the run on GitHub. Mergepace reads the run it saved for that start
(`GET /repos/{owner}/{repo}/actions/runs/{run_id}`) and cancels it
(`POST /repos/{owner}/{repo}/actions/runs/{run_id}/cancel`), only when GitHub
shows it was started from the launcher's own workflow file with
`workflow_dispatch` and is still queued or running. Other runs of the same
workflow go on. Source: GitHub's
[Cancel a workflow run](https://docs.github.com/en/rest/actions/workflow-runs#cancel-a-workflow-run).

It uses the same **Actions: read and write** permission as the start. Where
GitHub refuses, or gave no run ID (an older GitHub Enterprise server), the
run stops at its next call to Mergepace instead, as for kinds without a
stop. Mergepace never shows or logs GitHub's answer.

## The workflow file

The workflow file and the agent's sign-in are yours: Mergepace never
writes them. Rules for the file:

- Run on `workflow_dispatch` only, with the three inputs.
- Pass inputs to steps **only through `env:`**, never inside `run:` as
  `${{ inputs.… }}`: an input pasted into a script is a script injection.
- Give the job the fewest permissions it needs.

On GitHub, the ready-made file is **Mergepace launcher**
([github-actions.md](github-actions.md)): start there. A shorter starting
point, for an agent that pushes a branch and opens a pull request (put your
agent in `--agent`):

```yaml
name: Mergepace agent
on:
  workflow_dispatch:
    inputs:
      role:
        description: builder, reviewer or planner
        required: true
      start_id:
        description: Mergepace's start ID
        required: true
      reason:
        description: why Mergepace started this run
        required: false

permissions:
  contents: write
  pull-requests: write
  id-token: write # signs in to Mergepace with the job's identity token

concurrency:
  group: mergepace-${{ inputs.start_id }}

jobs:
  agent:
    runs-on: ubuntu-latest
    timeout-minutes: 180
    steps:
      - uses: actions/setup-go@v7
        with: { go-version: "1.27" }
      - run: go install github.com/mergepace/mergepace/cmd/mergepace@v0.1.0
      - name: Run the agent
        env:
          MERGEPACE_ROLE: ${{ inputs.role }}
          MERGEPACE_START_ID: ${{ inputs.start_id }}
          MERGEPACE_REASON: ${{ inputs.reason }}
          MERGEPACE_URL: https://mergepace.example.com
          # Your agent's own sign-in, e.g.:
          ANTHROPIC_API_KEY: ${{ secrets.ANTHROPIC_API_KEY }}
        run: mergepace work --once --role "$MERGEPACE_ROLE" --agent claude
```

`mergepace work --once` signs in with the job's identity token
(`id-token: write`), so the job needs no Mergepace key: it takes the
start's task, runs the agent and gives the task back
([../worker.md](../worker.md)).

Only a CI without identity tokens needs a key: make one on the repository's **Agents** page, save it as the CI secret `MERGEPACE_TOKEN`
add it to `env:`, and add `--repo <owner/name>` to the command
([github-app.md](../github-app.md), "Agent tokens"). That key serves one
role.

## Keep it safe

- **Protect your deploy workflows** with environments that need a
  reviewer. The Actions permission lets Mergepace start any workflow that
  runs on `workflow_dispatch`; Mergepace only starts the file a launcher
  names, but the permission doesn't limit that by itself.
- **Self-hosted runners:** run these jobs only on runners that never run
  code from outside pull requests (forks). See
  [self-hosted-runners.md](../self-hosted-runners.md).
- The `reason` input is Mergepace's own words, but treat every input as
  data: keep them in `env:`.

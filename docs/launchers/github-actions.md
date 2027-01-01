# GitHub Actions launcher

Run your agent in GitHub Actions, started by Mergepace when there is work.
You add one workflow file and two secrets. Nothing is pasted into
Mergepace: the secrets stay in GitHub, and Mergepace never sees them.

It is a [start event launcher](start-event.md) (kind `code_host_event`)
with a ready file: the workflow **Mergepace launcher**. The job signs in to
Mergepace with its own identity token, so it needs no Mergepace key.

## The quick way: the Agents page

On the repository's **Agents** page, press **Add an agent**, pick your agent,
then **Your CI** (you need admin access to the repository). The screen walks you
through every step below, one at a time:

1. If the Mergepace GitHub App lacks the **Actions** permission, a button
   opens GitHub to accept it.
2. **Open the pull request** opens a pull request that turns on
   `launch.start_event` in `.mergepace.yml`. Merge it. If Mergepace couldn't
   open it, **Open the settings change** opens the file on GitHub instead, and
   the screen gives the lines to copy when the file already exists.
3. Press **Make the file**. For a command of your own, also type the name of
   its key secret. For an agent that runs any provider's models (OpenCode),
   type the model as `provider/model`, such as
   `openrouter/anthropic/claude-sonnet-4.5`: Mergepace names the key secret
   after the provider (`OPENROUTER_API_KEY`), and you can change that name.
   The file serves the task sizes picked under **Add an agent**. **Open the file on GitHub** opens
   `.github/workflows/mergepace-launcher.yml` on GitHub's new-file page,
   filled in with this server's address and your choices. Pick "Create a
   new branch and start a pull request". The file is also there to copy.
   If the GitHub App has the optional **Workflows** permission, the button
   is **Open the pull request** instead: Mergepace opens a pull request on
   a `mergepace/ci-workflow` branch with the file, or updates the one
   already open, and you merge it. Without that permission, the screen
   says "To open it for you, accept the Workflows permission" with a link
   to the installation's page on GitHub, and the editor link works as
   before.
4. A link opens the repository's Actions secrets, where you add the two
   secrets.
5. When both changes are merged, Mergepace adds the launcher for you: one
   per role and tier picked under **Add an agent**, recorded as added by the
   admin who pressed **Open the file on GitHub**.

**More than one agent in CI.** Each agent you add here gets its own file,
named by Mergepace: the first is `mergepace-launcher.yml`, the next
`mergepace-launcher-2.yml`, then `mergepace-launcher-3.yml` (shown as
"Mergepace launcher 2", "Mergepace launcher 3" on the Actions tab). So a
second agent, or the same agent with another model or provider, leaves the
first file and its connection as they are. The screen names the file it
makes and the files already in use, and each waiting request shows with its
own file; each is added when its own file is merged, with the same checks.
On **Agents**, each connection is named by the file it runs, such as "Start
event (CI workflow): mergepace-launcher-2.yml". With the **Workflows**
permission, each file has its own pull request (`mergepace/ci-workflow` for
the first, `mergepace/ci-workflow-2` for the second, and so on).

Before it adds the launcher, Mergepace checks again that this person is
still an admin of the repository and that the merged file is exactly the
one it made. If the repository already had a different
`mergepace-launcher.yml`, Mergepace waits until your new file replaces it.
If the file was changed before it was merged, the person is no longer an
admin, or the changes haven't both landed within 30 days, nothing is added
and **Setup** in Settings shows **Add the connection** with the reason (it also
counts in the number on Setup in Settings and the status issue): an admin checks
the file, then presses **Add the connection** (or **Don't add it**). After
30 days, the row's one button is **Open the file again**, which goes back
to **Agents › Add an agent** (or **Don't add it**). If Mergepace only couldn't
read or save something just then, it tries again by itself once the
default branch changes, with every check made again: nobody needs to
press anything. Pressing **Open the file on GitHub**
again on the same screen replaces the earlier request for that file. If the repository is renamed or moved
to another owner meanwhile, the request follows it. On a server without a database or without the
Mergepace GitHub App, step 5 says so and the launcher is added by hand, as
in [start-event.md](start-event.md).

Mergepace never pushes to your main branch: each change is a pull request, and
you merge it. The screen needs the server's https address (`MERGEPACE_PUBLIC_URL`), which
the job's sign-in uses; without it the screen says so.

The rest of this page is the same steps by hand.

## 1. Add two secrets

In the repository's **Settings**, then **Secrets and variables**, then
**Actions**, add:

| Secret | What it is |
| --- | --- |
| Your agent's own API key | Named as the agent reads it: `ANTHROPIC_API_KEY` for Claude Code, `CODEX_API_KEY` for Codex, your provider's key (such as `OPENROUTER_API_KEY`) for OpenCode, and for your own command the name its docs give. The file passes it to the agent under the same name. |
| `AGENT_GITHUB_TOKEN` | A GitHub token that can push branches and open pull requests on this repository. The agent pushes and opens its pull requests with it. Without it, tests don't run on the agent's pull requests: GitHub starts no CI for pushes made with the job's own token. |

The job's own token (`GITHUB_TOKEN`) only reads (`contents: read`).

`MERGEPACE_TOKEN` isn't needed here. It is the fallback for a CI without
identity tokens: a repository key saved as a CI secret, for one role
([start-event.md](start-event.md)).

## 2. Add the file

Save the file below as `.github/workflows/mergepace-launcher.yml` on the
default branch, through a pull request ("Create a new branch and start a
pull request" on GitHub). Change three things in it: your Mergepace
address (`MERGEPACE_URL`), your agent (`MERGEPACE_AGENT`: an agent's name
such as `claude`, `codex` or `opencode`, or your own command, with its install line in
`MERGEPACE_AGENT_INSTALL`), the name of its key secret (the example's
`ANTHROPIC_API_KEY`, everywhere it appears), and the task sizes it serves
(`MERGEPACE_TIERS`). For OpenCode, also add the model under `env:` as
`MERGEPACE_MODEL_ARGS: "--model=<provider>/<model>"`, with
`--args "$MERGEPACE_MODEL_ARGS"` on the `mergepace work` line. The Agents page fills these in
for you (the key secret too, for a named agent) and opens GitHub with the file ready (see "The quick way" above).

```yaml
# Mergepace launcher: runs one agent when Mergepace starts it (docs/launchers/github-actions.md).
# Secrets: ANTHROPIC_API_KEY (the agent's own API key) and AGENT_GITHUB_TOKEN (a GitHub token that can push
# branches and open pull requests). Mergepace never sees them.
name: Mergepace launcher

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

# The job's own token only reads; the agent pushes with AGENT_GITHUB_TOKEN.
permissions:
  contents: read
  id-token: write # signs in to Mergepace with the job's identity token

# One run per start: a start run again waits for the first to finish.
concurrency:
  group: mergepace-launcher-${{ inputs.start_id }}
  cancel-in-progress: false

jobs:
  agent:
    runs-on: ubuntu-latest
    timeout-minutes: 180
    steps:
      - uses: actions/setup-go@v7
        with: { go-version: "1.27" }
      - name: Install mergepace
        env:
          MERGEPACE_VERSION: "v0.1.0"
        run: go install "github.com/mergepace/mergepace/cmd/mergepace@${MERGEPACE_VERSION}"
      - name: Install the agent
        env:
          MERGEPACE_AGENT_INSTALL: "npm install -g @anthropic-ai/claude-code"
        run: bash -c "$MERGEPACE_AGENT_INSTALL"
      - name: Let git push with AGENT_GITHUB_TOKEN
        env:
          GH_TOKEN: ${{ secrets.AGENT_GITHUB_TOKEN }}
        run: gh auth setup-git --hostname "${GITHUB_SERVER_URL#https://}"
      - name: Run the agent
        # Inputs and settings reach the script only as variables.
        env:
          MERGEPACE_URL: "https://mergepace.example.com"
          MERGEPACE_ROLE: ${{ inputs.role }}
          MERGEPACE_START_ID: ${{ inputs.start_id }}
          MERGEPACE_REASON: ${{ inputs.reason }}
          MERGEPACE_AGENT: "claude"
          MERGEPACE_CLONE: ${{ github.server_url }}/{repo}.git
          MERGEPACE_MAX_MINUTES: "170"
          MERGEPACE_TIERS: "light,standard,strong"
          ANTHROPIC_API_KEY: ${{ secrets.ANTHROPIC_API_KEY }}
          GH_TOKEN: ${{ secrets.AGENT_GITHUB_TOKEN }}
        run: |
          mergepace work --once --role "$MERGEPACE_ROLE" --agent "$MERGEPACE_AGENT" \
            --tiers "$MERGEPACE_TIERS" --clone "$MERGEPACE_CLONE" --max-minutes "$MERGEPACE_MAX_MINUTES"
```

A workflow file is a risky file (it changes what runs in your CI), so your
merge rules ask for an approval before it merges; read it first. The
file:

- runs on `workflow_dispatch` only, with the three inputs Mergepace sends
  (`role`, `start_id`, `reason`);
- passes those inputs, and the values you set (the model too), to its
  steps only through `env:`, never inside a `run:` script;
- installs a pinned `mergepace` (`v0.1.0`) and your agent, then runs
  `mergepace work --once`. That signs in with the job's identity token
  (`permissions: id-token: write`), takes the task, runs the agent, and
  gives the task back;
- stops the agent after 170 minutes (`--max-minutes`), with the job's own
  time limit 10 minutes later, so the task is always given back;
- runs one job per start (`concurrency`), so a start run again by hand
  waits for the first run.

## 3. Turn on the start event and add the launcher

As for every start event launcher ([start-event.md](start-event.md), "Turn
it on"):

1. In `.mergepace.yml`, set `launch.start_event: true`.
2. Give the GitHub App the **Actions: read and write** permission (the Agents page asks for it in the same step).
3. Add the launcher with the file's name, `mergepace-launcher.yml` (or
   `mergepace-launcher-2.yml` and so on for a later file).

## What each trigger does

There is one: **`workflow_dispatch`**, which Mergepace uses to start the
workflow when it wants an agent. Mergepace saves the run's ID, and only
that run can sign in: a run someone starts by hand on the Actions tab gets
no key and stops at once. That is also why the file has no schedule and no
`repository_dispatch` trigger: those runs could never sign in. If a start
is missed, Mergepace starts again by itself (the 10-minute call-in rule,
[README.md](README.md)).

**Stop this run** on the Agents page cancels that run on GitHub too, and no
other run of the file ([start-event.md](start-event.md#stop-this-run)).

## If it doesn't work

- Check the two secrets are set, with exactly these names.
- Open the **Actions** tab on GitHub and look at the last run of
  "Mergepace launcher".
- If its pull requests show no test results, the GitHub token secret is
  missing or lacks pull request access.

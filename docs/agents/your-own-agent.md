# Your own agent (`--agent "<command>"`)

The worker runs [Claude Code](claude.md), [Codex](codex.md), [OpenCode](opencode.md) and [Google Antigravity](antigravity.md) through agent adapters that know their options and read their usage. Any other command works too:

```sh
mergepace work --agent "./my-agent.sh"
```

A command with no adapter has no headless defaults, no tier presets and no usage reading (its runs count as "not known"); its options are the ones you give. This page is what such a command gets and what it has to do.

## What the command gets

- **The task, two ways.** The task text (the role text, the start's reason, and for a builder the task it took, with body and "done when") arrives on **standard input**, and the same text is in the file **`MERGEPACE_PROMPT_FILE`** names, for a command that reads a file rather than stdin. The file is beside the start's folder, private to you, and removed when the run ends.
- **The working folder.** The command runs in a fresh, empty folder of its own, removed after the run, so two starts never edit the same files. With `--clone "https://git.example.com/{repo}.git"` the worker clones the repository there first (`{repo}` is `owner/name`), using this computer's own git sign-in; without it the folder is empty and the agent fetches the code itself.
- **The environment.** Only these come from Mergepace: `MERGEPACE_URL`, `MERGEPACE_TOKEN` (the start key for this one run), `MERGEPACE_START_ID`, `MERGEPACE_TIER`, `MERGEPACE_REPO`, `MERGEPACE_AGENT` and `MERGEPACE_PROMPT_FILE`. Every other `MERGEPACE_` variable is removed, so no access key reaches the agent. The start key calls the Mergepace API and the MCP tools ([worker](../worker.md)); it can't approve or merge for a builder.

## What the command must do

1. Do the task in its folder.
2. Push a branch to the repository — not its default branch — with its own git sign-in on this machine.
3. Open the pull request (its body closing the task's issue, e.g. `Closes #12`).
4. Exit `0`. A non-zero exit is reported as a failed run.

The worker never pushes or opens the pull request for it. When Mergepace runs as a GitHub App, git in the run gets access from Mergepace that can push the branch but can't open a pull request; the start text then tells the agent to give its claim back with the pushed branch (`release_claim` with `pushed_branch`), and with `handoff.open_pull_request` on, Mergepace opens the pull request. Otherwise the branch and the pull request are the agent's own, with its own credentials.

## When the agent can't open pull requests: `--open-pr`

Some agents only edit files and can't talk to the git host. For those, `--open-pr "<command>"` has the **worker** do it after the run:

```sh
mergepace work --agent "./my-agent.sh" \
  --clone "https://git.example.com/{repo}.git" \
  --open-pr 'gh pr create --head "$MERGEPACE_BRANCH" --base "$MERGEPACE_BASE" --title "$MERGEPACE_PR_TITLE" --body "$MERGEPACE_PR_BODY"'
```

After a **builder** run that exits `0` and changed something, the worker commits what the agent left, pushes a branch (one the agent made, or `builder/<start id>` if it stayed on the default branch), and then runs your command to open the pull request. The push uses the run's access from Mergepace when it has some; your command opens the pull request **with this computer's own sign-in**, never with Mergepace's App access. It's the worker acting for you, so it's opt-in per worker, and it needs `--clone` (the worker needs a clone to push from). A run that changed nothing opens nothing.

Your command runs in the clone, with the branch and the proposed pull request in its environment:

| Variable | What it is |
|---|---|
| `MERGEPACE_BRANCH` | The branch that was pushed. |
| `MERGEPACE_BASE` | The repository's default branch, to open the pull request against. |
| `MERGEPACE_PR_TITLE` | A title: the task's, when known. |
| `MERGEPACE_PR_BODY` | A body that closes the task's issue (`Closes #N`). |
| `MERGEPACE_REPO`, `MERGEPACE_START_ID`, `MERGEPACE_TASK` | The repository, the start, and the task's reference. |

If the branch was on the git host already (a fix to an open pull request), the worker pushes to it and leaves the pull request to update itself, without running your command. Reviewer runs never open pull requests, so `--open-pr` is ignored for them.

## Recipes

Each runs through `--agent "<command>"`. Run the worker in its own VM or container: the command can run anything in its folder.

- **A shell script of your own.** Read the task from `MERGEPACE_PROMPT_FILE` (or stdin), do the work, and either open the pull request yourself or let `--open-pr` do it:

  ```sh
  #!/bin/sh
  task=$(cat "$MERGEPACE_PROMPT_FILE")
  # ... make changes from "$task" ...
  ```

- **GitHub Copilot's command line.** It reads the task from stdin, so it needs no script. Install it with `npm install -g @github/copilot`, sign in once with `copilot login`, then:

  ```sh
  mergepace work --agent "copilot --no-ask-user --allow-tool=write --allow-tool=shell" \
    --clone "https://github.com/{repo}.git"
  ```

  It may edit files in its folder and run commands without asking, and asks for nothing else (a run can't answer, so anything else is refused). Its usage isn't read, so its runs count as "not known".

- **An agent that only edits files** (no git host access): use `--open-pr` as above. The agent reads the task, edits files, and exits; the worker pushes and opens the pull request.

- **An agent that opens pull requests itself:** let it read `MERGEPACE_PROMPT_FILE`, push a branch and open the pull request with its own sign-in, then exit `0`. Leave `--open-pr` off.

For an agent people share, write it an adapter instead (one small package in `internal/agent`, see [integrations](../integrations.md)): it then has headless defaults, tier presets and usage reading, and needs none of this.

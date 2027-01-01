# Saved work: nothing lost when a run stops

When an agent stops before it is done (its credits ran out, it reached a time limit, it crashed), its edits so far are kept: a small script saves them to a branch of their own as the run goes, so at most about 5 minutes of work is lost. It costs no tokens: the script does it, not the agent. Design: [docs/design/resume](design/resume/README.md), sections 1 and 2.

Saving writes to your repository, so it is off until an admin turns it on. With it off, Mergepace names no saved branch and the script saves nothing.

## Turn it on

On **Setup**, open the step **Saved work** and press **Save work as it goes**. One press turns the setting on for the repository and opens one pull request with the script and its hooks for Claude Code; every hook you already have stays. Merge it, and saving starts with the first run after that. Before you press, the step says who can read the saved branches. It is done when the script is on the default branch and the setting is on, and says which of the two is missing otherwise. Only someone who may change the setup can press it.

For several repositories at once, press **Set up several** on the workspace's **Home**, keep **Saved work** picked and tick the repositories. One press does the same in each: the setting, and one pull request to merge. A public repository isn't ticked in advance, and says why. Only repositories where you may change the setup are listed.

To do it by hand instead, two things are needed: the setting, and the script where your agents run.

1. **The setting**, [`save_work`](guide/reference/settings-file.md#save_work), at any level:
   - for one repository, on **Agents › Connections**, under **Changed less often**: **Save work as it goes**;
   - for a workspace or a repository, with the [settings API](guide/reference/agent-tools-and-api.md): `save_work` set to `"on"` (`/api/v1/levels/settings/save_work`);
   - for every repository on your own server, in its `.mergepace.yml`: `save_work: on`.
2. **The script.** Runs that [`mergepace work`](worker.md) starts have it already. For Claude Code, add it as [below](#with-claude-code). Any other agent that can run a command can call it [by hand](#by-hand).

A workspace, or the server's file, can lock it off for the levels below. Any value Mergepace can't read counts as off.

**On a public repository, saved branches are public**, like any branch: anyone can read unfinished edits there until the branch is deleted. Don't turn it on where that isn't fine.

It works for repositories on GitHub, on a server with a database (Mergepace remembers each saved branch there, so it can delete it).

## What it does

- **Every 5 minutes while the run works, when something changed, and once more when the run stops**, it commits the run's edits and pushes them to the claim's **saved branch**, named by Mergepace under `mergepace/saved/`. It never pushes anywhere else, and a saved branch never counts as work handed in. One save runs at a time: the last one waits for a save that is still running (at most two and a half minutes), and that save is never cut off.
- **The agent's own work is never touched.** The script commits from an index of its own: the agent's branch, staging, files and history stay as they were. The saved commit's parents are the agent's last commit and the last save, so the saved branch only moves forward.
- **Only the claim's files are saved.** Never an ignored file, and never a file that looks like it holds a secret (the same check as the "No secrets in the code" rule, and files such as `.env`, `*.pem` or `id_rsa`), nor a file over 5 MB. The commit message names each file it left out, and why, so nothing is dropped in silence.
- **The last save says why the run stopped**, in fixed lines Mergepace reads:

  ```
  Mergepace-Start: s-7f3c01a9b2
  Mergepace-Stopped: credits
  Mergepace-Resets-At: 2026-12-27T15:45:00Z
  Mergepace-Left-Out: .env (may hold a secret)
  ```

  `Mergepace-Stopped` is `credits`, `time_limit` or `error`; it is left out when the run ended by itself. `Mergepace-Resets-At` is there only when the reset time is known.

  The push itself brings these lines to Mergepace, so a run that can't reach it still says why it stopped. After `credits`, the account's connections wait: one run tries again at the reset time (each day when it is more than a day away), or after 30 minutes and then every hour when no time is known, and once a run calls in, the others follow. Mergepace reads the lines only on the claim's own saved branch, pushed by the account the run called in as. They can only make starts wait, never start or end anything.
- **It never stops the agent.** Any failure (no saved branch, a push refused, git missing) ends quietly. The last save's lines are in `.git/mergepace-save.log`.

## The saved branch

- Each claim gets its own, named by Mergepace for the task: `mergepace/saved/issue-12/20261227-0f3c9a1b2c4d`. The claim's ID isn't in it.
- Mergepace deletes it when the task's pull request merges or its issue closes, and otherwise 7 days after its last push. It deletes only branches it named itself.
- It never gets a pull request from Mergepace, a reviewer or a merge check, and an agent can't hand it in as its work. If someone opens a pull request from it, Mergepace leaves it out and `can_merge` answers that it never merges: open one from the task's own branch.
- Files added to a claim later (`add_files`) are saved from the agent's next `next_task` or `claim_task` answer on.

## The next run goes on from it

When Mergepace hands the task out again, the answer has a `resume_note` ([what it says](guide/reference/agent-tools-and-api.md#tasks-and-claims)): it names the last saved branch when that holds edits newer than what the run pushed, the files changed, and the files the save left out. The next agent starts from that branch, reads the difference and goes on, on the task's own branch: it never pushes to the saved one, and gets a saved branch of its own. On the computer where the run stopped, [`mergepace work`](worker.md#an-interrupted-run-goes-on-where-it-was) goes on in that run's own folder and session when it can, and uses the note when it can't. If the stopped run wakes up later, its first call to Mergepace tells it to stop, so two runs never work on the same task.

## With Claude Code

Setup's **Save work as it goes** adds these two files. By hand: copy [`mergepace-save.sh`](agents/claude-code/mergepace-save.sh) to `.claude/hooks/mergepace-save.sh` and add its hooks to `.claude/settings.json`:

```json
{
  "hooks": {
    "PostToolUse": [
      { "hooks": [ { "type": "command", "command": "sh \"$CLAUDE_PROJECT_DIR/.claude/hooks/mergepace-save.sh\"", "timeout": 10 } ] }
    ],
    "Stop": [
      { "hooks": [ { "type": "command", "command": "sh \"$CLAUDE_PROJECT_DIR/.claude/hooks/mergepace-save.sh\"", "timeout": 10 } ] }
    ],
    "StopFailure": [
      { "hooks": [ { "type": "command", "command": "sh \"$CLAUDE_PROJECT_DIR/.claude/hooks/mergepace-save.sh\"", "timeout": 10 } ] }
    ],
    "SessionEnd": [
      { "hooks": [ { "type": "command", "command": "sh \"$CLAUDE_PROJECT_DIR/.claude/hooks/mergepace-save.sh\"", "timeout": 10 } ] }
    ]
  }
}
```

The hook returns at once: the save runs as a process of its own, in a session of its own, so it isn't cut off when Claude Code exits. A turn that failed because the account is out of credits (`rate_limit`, `billing`) is saved as `credits`. Needs `sh` and `git`, and `jq` to read the hook's input and the claim from the run's transcript.

## With mergepace work

[`mergepace work`](worker.md) runs the same script for agents that have no hooks: every 5 minutes while the agent works and once more when it stops, with `time_limit` when the run reached its time limit and `error` when the agent ended with an error. It writes the claim where the script reads it (`.git/mergepace-save` in the start's folder, never committed). Runs a worker starts as a separate agent user are saved too, by that user's own copy of `mergepace`, because the folder is that user's; one the worker stops (at the time limit too) is then saved with `error`. When that copy isn't the worker's version, `mergepace work` says so when it starts and those runs aren't saved until you run the setup command it names.

## Where the script finds the claim

The script saves only when Mergepace named a saved branch for the run's claim. It reads, in order:

1. `.git/mergepace-save`: lines `branch=mergepace/saved/…`, `path=<a file or glob of the claim>` (one per path) and `start_id=s-…`; `mergepace work` writes it.
2. The run's transcript (Claude Code): the last `next_task` or `claim_task` answer's `saved_branch` and `save_paths`. Only those two fields are read, and each is checked: a branch outside `mergepace/saved/` or a path with `..` counts for nothing.

The start ID comes from there, from `.git/mergepace-agent`, or from `MERGEPACE_START_ID`. In the claim's paths `*` stays within one folder and `**` goes through folders, as Mergepace matches them.

## By hand

```sh
sh .claude/hooks/mergepace-save.sh save                                   # save now, if 5 minutes passed and something changed
sh .claude/hooks/mergepace-save.sh stop credits 2026-12-27T15:45:00Z      # the last save, with why and the reset time
```

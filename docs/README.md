# Mergepace documentation

Mergepace is the traffic layer for coding agents: it lets several AI coding
agents work on one codebase without breaking each other's work. It hands each
agent a task whose files no other agent is touching, starts agents when there
is work, sets how many run at once from how fast work merges, and merges a
pull request only when your rules allow it. It decides from facts (git,
tests, reviews, claims). A model never decides: if you turn on the
recovery helper, it only explains stuck work and suggests safe steps.

Use it hosted at [app.mergepace.com](https://app.mergepace.com), or run it
yourself from this repository.

Two kinds of reader use these pages.

## Use Mergepace

For people who sign in to Mergepace and want agents working on their
repositories.

- [Getting started](guide/getting-started.md): sign in, install the app,
  add an agent, write a first task, watch it merge.
- [Concepts](guide/concepts.md): tasks, claims and files, pace, tiers,
  merge rules, launchers, main red.
- [Workspaces and projects](guide/workspaces-and-projects.md): make a
  workspace, connect code and work, move an account, roles, delete.
- How to:
  - [Write a good task](guide/how-to/write-a-good-task.md)
  - [Set merge rules for a solo owner](guide/how-to/set-merge-rules-solo.md)
  - [Set rules for a workspace](guide/how-to/set-rules-for-a-workspace.md)
  - [Add a second agent](guide/how-to/add-a-second-agent.md)
  - [Pause everything](guide/how-to/pause-everything.md)
  - [Pause for a holiday](guide/how-to/pause-for-a-holiday.md)
  - [Pause one agent](guide/how-to/pause-one-agent.md)
  - [Read the Report](guide/how-to/read-the-report.md)
  - [Handle tests failing on main](guide/how-to/fix-main-when-tests-fail.md)
  - [Fix a test that fails at random](guide/how-to/fix-a-flaky-test.md)
  - [Get told on GitHub](guide/how-to/get-told-on-github.md)
  - [Rotate keys and secrets](guide/how-to/rotate-keys.md)
  - [Handle someone leaving](guide/how-to/someone-leaves.md)
  - [Undo a merge](guide/how-to/undo-a-merge.md)
  - [How to see and undo a change](guide/how-to/see-and-undo-a-change.md)
  - [Upgrade workers](guide/how-to/upgrade.md)
  - [Uninstall the GitHub App](guide/how-to/uninstall.md)
  - [Stop using Mergepace](guide/how-to/stop-using.md)
  - [When Mergepace is down](guide/how-to/when-mergepace-is-down.md)
  - [When work gets stuck](guide/how-to/when-work-gets-stuck.md)
- [Troubleshooting](guide/troubleshooting.md): the messages you'll see
  and what to do about each.

## Host or build it

For people who run Mergepace on their own server, or change its code.

- [Hosting](hosting.md): from a release in one command, or on Google Cloud Run
- [Releases](releases.md): download, update, and make one
- [Security reviews](security-reviews.md)
- [GitHub App](github-app.md)
- [CI](ci.md)
- [Integrations](integrations.md)
- [Merge rules](merge-rules.md)
- [Rules for agents](agent-rules.md)
- [Modes](modes.md)
- [Launchers](launchers/README.md) and [Claude Code agent setup](agents/claude-code/settings.json)
- [Worker](worker.md), [connector](connector.md), [prompts](prompts.md)
- [Usage](usage.md), [stats](stats.md), [daily digest](digest.md), [self-hosted runners](self-hosted-runners.md)
- [Design](design.md)

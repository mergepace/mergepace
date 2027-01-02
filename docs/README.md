# Mergepace documentation

Mergepace is merge control for coding agents: it lets them merge, on your
rules. Your agents open pull requests. Mergepace merges the ones that pass
your tests and your rules. It shows you why, and tells you when something
needs you.

[New to this?](guide/new-to-this.md) A pull request is a finished change that
an agent offers you. Merging puts it into your code.

Your rules decide, from tests, files, size, labels and approvals. A reviewer
agent, a second AI agent that reads the change first, counts only where your
rules say so. Mergepace itself never asks an AI model whether to merge.

Mergepace can also hand out the work. Each agent gets a task whose files no
other agent is touching, and agents start when there is work.

Use it hosted at [app.mergepace.com](https://app.mergepace.com), or run it
yourself from this repository.

## Use Mergepace

For people who sign in to Mergepace and want agents working on their
repositories.

- [Getting started](guide/getting-started.md): sign in, install the app,
  pick how careful to be, watch a first change merge.
- [New to this?](guide/new-to-this.md): agents, pull requests, merging and
  tests in plain words.
- [Concepts](guide/concepts.md): tasks, claims and files, pace, tiers,
  merge rules, launchers, when tests fail on main.
- [Workspaces and groups](guide/workspaces-and-projects.md): make a
  workspace, connect code and work, move an account, roles, delete.
- How to:
  - [I don't write code](guide/how-to/i-dont-write-code.md)
  - [Answer a question](guide/how-to/answer-a-question.md)
  - [Land any pull request](guide/how-to/land-any-pull-request.md)
  - [Write a good task](guide/how-to/write-a-good-task.md)
  - [Set merge rules for a solo owner](guide/how-to/set-merge-rules-solo.md)
  - [Set rules for a workspace](guide/how-to/set-rules-for-a-workspace.md)
  - [Connect a Claude Code scheduled task](guide/how-to/claude-code.md)
  - [Add a second agent](guide/how-to/add-a-second-agent.md)
  - [Start agents with a webhook](guide/how-to/webhook.md)
  - [Connect Linear](guide/how-to/linear.md)
  - [Connect Jira](guide/how-to/jira.md)
  - [Connect ClickUp](guide/how-to/clickup.md)
  - [Pause everything](guide/how-to/pause-everything.md)
  - [Pause for a holiday](guide/how-to/pause-for-a-holiday.md)
  - [Go away without worrying](guide/how-to/go-away.md)
  - [Pause one agent](guide/how-to/pause-one-agent.md)
  - [Read the Report](guide/how-to/read-the-report.md)
  - [Handle tests failing on main](guide/how-to/fix-main-when-tests-fail.md)
  - [Fix a test that fails at random](guide/how-to/fix-a-flaky-test.md)
  - [Fix errors from your app](guide/how-to/fix-errors-from-your-app.md)
  - [Get told on GitHub](guide/how-to/get-told-on-github.md)
  - [Give people a role](guide/how-to/people.md)
  - [Find a setting](guide/how-to/settings.md)
  - [Rotate keys and secrets](guide/how-to/rotate-keys.md)
  - [Handle someone leaving](guide/how-to/someone-leaves.md)
  - [Undo a merge](guide/how-to/undo-a-merge.md)
  - [How to see and undo a change](guide/how-to/see-and-undo-a-change.md)
  - [Upgrade workers](guide/how-to/upgrade.md)
  - [Uninstall the GitHub App](guide/how-to/uninstall.md)
  - [Stop using Mergepace](guide/how-to/stop-using.md)
  - [When Mergepace is down](guide/how-to/when-mergepace-is-down.md)
  - [When work gets stuck](guide/how-to/when-work-gets-stuck.md)
  - [When a run stops calling in](guide/how-to/a-claim-whose-run-went-quiet.md)
- [Troubleshooting](guide/troubleshooting.md): the messages you'll see
  and what to do about each.

## Host or build it

For people who run Mergepace on their own server, or change its code.

- [Hosting](hosting.md): from a release in one command, or on Google Cloud Run
- [Releases](releases.md): download, update, and make one
- [Sell plans on a shared server](guide/how-to/plan-providers.md)
- [Security reviews](security-reviews.md)
- [GitHub App](github-app.md)
- [CI](ci.md)
- [Integrations](integrations.md)
- [Merge rules](merge-rules.md)
- [Rules for agents](agent-rules.md)
- [Modes](modes.md)
- [Grok Build's command line](agents/grok-build.md) (formerly Cursor), started on your computer
- [GitHub Copilot's command line](agents/copilot.md), started on your computer
- [Launchers](launchers/README.md) and [Claude Code agent setup](agents/claude-code/settings.json)
- [Worker](worker.md), [connector](connector.md), [prompts](prompts.md)
- [Usage](usage.md), [stats](stats.md), [daily digest](digest.md), [self-hosted runners](self-hosted-runners.md)
- [Design](design.md)

# Start by a label

Some agents start by themselves when an issue gets a label: a workflow of your
own, for example. With this kind, Mergepace adds the label for you when a task
is free, so you paste no key and no address.

## What Mergepace does

When it needs a builder and a task is free, Mergepace:

1. picks the task it would hand to any connected agent;
2. claims it under the agent's name (the label, e.g. `my-agent`);
3. adds the label to the task's issue.

The agent starts on the code host's side. While the launcher exists, its label
counts as taken (like `agents.labels` in `.mergepace.yml`), so no other agent
is handed an issue that carries it. Its pull requests count as agent work: an
agent's own app account (a login ending in `[bot]`) is already one.

This kind starts **builders only**. It never starts a reviewer.

## Stop this run

The agent runs on its own platform, which Mergepace only reaches through the
label, and taking a label off doesn't stop a run. So **Stop this run** on the Agents page ([README.md](README.md#stopping-one-run)) refuses the run's next
call to Mergepace, and the run ends there. To end it sooner, stop it on the
agent's own page.

## Needs Issues: write

Adding a label writes to your repository's issues, so the Mergepace GitHub
App needs the optional **Issues: write** permission (Setup, Optional).
Without it, Mergepace doesn't add the launcher and says what to turn on:
"Mergepace can't manage labels here yet: turn on Issues: write (Setup,
Optional)." Turn the permission on, then add it again. If the permission is
taken away later, the next start marks the launcher broken with the same
words, and gives the claim back, so the task isn't held.

## Add it

On the Agents page, open **Add an agent**, pick **Another agent**, then
**Start by a label**. Type the label your agent starts on and press **Save and
test**. The label must already exist on the repository (1 to 50 characters, no
commas).

To add it from a script instead, use the API (`POST /api/v1/launchers`):
`kind` is `issue_label` and `url` holds the label. Leave `secret` and `roles`
out: Mergepace keeps no secret for it, and it starts builders only.

```json
{"repo": "acme/app", "kind": "issue_label", "url": "my-agent"}
```

Mergepace then makes a first start, as for any new launcher: it labels the
first free task. A new or removed launcher's label counts as taken (or stops
counting) within a minute.

## Jules has closed

Google closed Jules on December 31, 2026. Mergepace no longer adds the label
`jules`: a connection that names it stops and says so, its label no longer
counts as taken, and its tasks go to your other agents. Remove the connection,
and add [Google Antigravity](antigravity.md) or another agent.

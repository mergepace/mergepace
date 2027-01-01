# Google Antigravity

Mergepace starts [Google Antigravity](https://antigravity.google)'s command line, `agy`, on a computer you leave running, when there is work. It uses the Google account you already signed in with there.

On the repository's **Agents** page, press **Add an agent**, pick **Google Antigravity**, then **A computer or server**, and run the line it shows.

To tell it yourself when to take a task, connect it to Mergepace instead: [Google Antigravity](../launchers/antigravity.md).

This follows Antigravity's own documentation of December 31, 2026. Nobody has run it with a real account yet, so watch its first task.

## Install and sign in

- Check: `agy --version`. When it fails, `mergepace work` at a terminal stops and prints the two commands below.
- Signed in: `agy login --status` succeeds (its output is never shown or sent).
- Install: `curl -fsSL https://antigravity.google/cli/install.sh | bash` (macOS and Linux; for Windows, see [Google's page](https://antigravity.google/docs/getting-started/)).
- Sign in: `agy login`. The sign-in stays with you on that machine; Mergepace never sees it.
- Pick your model with `--args "--model <model>"`; `agy models` lists them.

## Details for engineers

`mergepace work --agent antigravity --print` shows exactly what runs on each tier. The adapter is in `internal/agent/antigravity.go`.

### What runs

```sh
agy --output-format stream-json <defaults> <--args> -p "<task>"
```

`-p` runs one start headless, with the task as its value. `--output-format stream-json` prints the events the worker reads usage from.

**Headless defaults** (what they are for: [Workers](../worker.md#run-it)):

```
--mode accept-edits --settings '{"permissions":{"allow":["command(*)"],"deny":["mcp(*)"]}}'
```

It may edit files in its folder and run any command, without asking. The settings count for this run alone, and `agy` saves them nowhere. They leave out the tools of your MCP servers: a Mergepace connector among them would act as you, while the run has its own start key. A run can't ask, so `agy` skips anything else, such as reading a web page with its own tool. The shell can still reach anything this user can, network included: limiting that is the container's job, so run the worker in its own VM or container.

**A run that was refused something still ends with exit code 0.** When it did nothing, its task goes back to the queue, with the agent's last message as the reason.

Replace the defaults with `--agent-args "<args>"` (or `"agent-args"` in the settings file); `--agent-args ""` passes none. If `--args` or a `--<tier>` sets `--mode` or `--settings`, or skips every permission, the worker refuses to start: put those options in `--agent-args` instead.

**"Looser:"** Before the worker starts, `mergepace work` (and `--print`, and `mergepace setup --service`) lists under "Looser:" what your arguments allow beyond these defaults: another `--mode` or `--settings`, either of them left out, `--add-dir`, `--dangerously-skip-permissions`, and any option the adapter doesn't know (it counts as looser). See [Workers](../worker.md).

**Tier presets:** none, so every tier uses your default model. Give each tier its own, for example: `--tiers light,standard,strong --light "--effort low" --strong "--effort high"`. Which efforts there are depends on the model.

### In CI

Not offered. Antigravity's documentation doesn't say how a CI job signs in with a plan, and an API key alone does nothing there.

### Usage

The worker reads the tokens of the last event, `result`, and reports them for the start ([usage](../usage.md)). There is no snapshot before the run ends. A status other than `SUCCESS` counts as an error.

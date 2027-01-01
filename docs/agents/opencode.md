# OpenCode

Mergepace starts [OpenCode](https://opencode.ai) on a computer you leave running, when there is work. You use the model provider you already signed in to in OpenCode.

On the repository's **Agents** page, press **Add an agent**, pick **OpenCode**, then **A computer or server**, and run the line it shows.

## Install and sign in

- Check: `opencode --version`. When it fails, `mergepace work` at a terminal stops and prints the two commands below.
- Signed in: `opencode auth list` counts at least one saved sign-in or one provider key in the environment (its output is never shown or sent).
- Install: `npm install -g opencode-ai`
- Sign in: `opencode auth login`, then pick your provider. The sign-in stays with you on that machine; Mergepace never sees it.
- Pick your model once in OpenCode's own settings, or pass it: `--args "--model <provider>/<model>"`.

## Details for engineers

`mergepace work --agent opencode --print` shows exactly what runs on each tier. The adapter is in `internal/agent/opencode.go`.

### What runs

```sh
opencode run --format json --title Mergepace <defaults> <--args> -- "<task>"
```

`run --format json` is always there: it runs one start headless and prints the events the worker reads usage from. The title saves the model call OpenCode otherwise makes to name the session. The task is the last argument, after `--`.

**Headless defaults** (what they are for: [Workers](../worker.md#run-it)):

```
--pure --agent mergepace
```

`mergepace` is a profile the worker gives OpenCode for the run (in `OPENCODE_CONFIG_CONTENT`; no file is written). It denies every tool, then allows reading, editing, searching, the shell, to-do lists and skills. So these stay off, whatever your own settings say: web pages and searches, subagents, `.env` files, files outside the agent's folder, and the tools of your MCP servers. A Mergepace connector among them would act as you, while the run has its own start key. `--pure` leaves out your plugins. The shell can still reach anything this user can, network included: limiting that is the container's job, so run the worker in its own VM or container.

Replace the defaults with `--agent-args "<args>"` (or `"agent-args"` in the settings file); `--agent-args ""` passes none. If `--args` or a `--<tier>` sets `--agent`, `--pure` or `--auto`, the worker refuses to start: put those options in `--agent-args` instead.

**"Looser:"** Before the worker starts, `mergepace work` (and `--print`, and `mergepace setup --service`) lists under "Looser:" what your arguments allow beyond these defaults: `--auto`, another `--agent`, `--dir`, `--agent-args` without the profile or without `--pure`, and any option the adapter doesn't know (it counts as looser). See [Workers](../worker.md).

**Tier presets:** none. OpenCode has no names for a light or a strong model, so every tier uses your default model. Give each tier its own: `--tiers light,standard,strong --light "--model <provider>/<small>" --strong "--model <provider>/<big>"`.

### In CI

OpenCode has no model of its own in CI, so **Agents › Add an agent › In my CI** asks for one, as `provider/model` (such as `openrouter/anthropic/claude-sonnet-4.5`). The workflow file passes it to `mergepace work` as `--args "--model=…"`, through `env:` only. The key's secret is named after the provider: `OPENROUTER_API_KEY` for `openrouter/…`, `ANTHROPIC_API_KEY` for `anthropic/…`, `GOOGLE_GENERATIVE_AI_API_KEY` for `google/…`, and `OPENCODE_API_KEY` for OpenCode's own model service (`opencode/…`). Change the name on the page if your provider names its key differently; for a provider whose sign-in isn't one key (such as `amazon-bedrock`), type the name yourself.

### Usage

The worker adds up the tokens of the `step_finish` events, and reports them for the start ([usage](../usage.md)).

# Codex (`--agent codex`)

The agent adapter for [Codex](https://github.com/openai/codex), in `internal/agent/codex.go`. `mergepace work --agent codex --print` shows exactly what runs on each tier.

## Install and sign in

- Check: `codex --version`. When it fails, `mergepace work` at a terminal stops and prints the two commands below.
- Signed in: `codex login status` (it fails until you sign in; its output is never shown or sent). Without a terminal the worker waits instead, offered nothing, and checks again every minute.
- Install: `npm install -g @openai/codex`
- Sign in: `codex login`. The sign-in stays with you on that machine; Mergepace never sees it.

## What runs

```sh
codex exec --json --skip-git-repo-check <defaults> <--args> <tier preset> -- "<task>"
```

`exec --json` is always there: it runs one start headless, never asks for approval, and prints the events the worker reads usage from. The task is the last argument, after `--`.

`--skip-git-repo-check` is always there too. Codex ends at once in a folder that isn't a git repository, and each start gets its own empty folder. The option switches off that one check: the sandbox below stays as it is, and the folder isn't saved as trusted.

Codex can't write the `.git` of the folder it starts in, so it couldn't make a branch there. It clones the repository into a subfolder of its own. With `--clone` the worker puts the clone in a subfolder and tells Codex so; with `--open-pr` the clone is the start's folder itself, as the worker makes the branch.

**Headless defaults** (what they are for: [Workers](../worker.md#run-it)):

```
--sandbox workspace-write -c sandbox_workspace_write.network_access=true
```

The sandbox lets it write only in its folder. The network is on, because the agent pushes and calls Mergepace; limiting the network is the container's job, so run the worker in its own VM or container. Replace the defaults with `--agent-args "<args>"` (or `"agent-args"` in the settings file); `--agent-args ""` passes none. If `--args` or a `--<tier>` sets `--sandbox` (`-s`), `--full-auto`, a profile (`-p`/`--profile`, which can set `sandbox_mode`) or a `-c sandbox_…` setting (also written `-csandbox_…` or `-c=sandbox_…`), the worker refuses to start: the two would add up and could allow more than you meant, so put those options in `--agent-args` instead. The defaults' `--sandbox workspace-write` also overrides the `sandbox_mode` in Codex's own `config.toml`.

**"Looser:"** Before the worker starts, `mergepace work` (and `--print`, and `mergepace setup --service`) lists under "Looser:" what your arguments allow beyond these defaults: `--sandbox danger-full-access` (also as `-c sandbox_mode=…`), `--dangerously-bypass-approvals-and-sandbox`, `-p`/`--profile`, `--add-dir`, `-C`/`--cd`, `-c sandbox_workspace_write.writable_roots=…`, any other `-c` setting but the model, reasoning and network ones, `--agent-args` that set no sandbox (the one in Codex's `config.toml` then applies, which Mergepace can't compare), and any option the adapter doesn't know (it counts as looser). See [Workers](../worker.md).

**Tier presets:** Codex has no stable model alias, so every tier uses your default model and sets how hard it reasons:

| Tier | Preset |
|---|---|
| light | `-c model_reasoning_effort=low` |
| standard | `-c model_reasoning_effort=medium` |
| strong | `-c model_reasoning_effort=high` |

Newer versions of Codex replace that setting with `--effort`. Where `codex exec --help` lists it, the worker passes `--effort low`, `medium` or `high` instead.

The worker serves `standard` unless you say otherwise: `--tiers light,standard,strong` serves those tiers with the presets. `--light`, `--standard` or `--strong "<args>"` replace that tier's preset (and serve it), e.g. `--strong "-m <model> -c model_reasoning_effort=high"`. `--args "<args>"` come before the preset, for every tier, so a tier's own arguments win. If `--args` sets `-c model_reasoning_effort` or `--effort`, the presets are left out and every tier without its own `--<tier>` runs with yours.

## Usage

The worker reads the tokens from the `turn.completed` events `codex exec --json` prints, and reports them for the start ([usage](../usage.md)).

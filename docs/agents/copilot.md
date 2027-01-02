# GitHub Copilot's command line

Mergepace starts [GitHub Copilot's command line](https://docs.github.com/copilot/how-tos/copilot-cli) on a computer you leave running, when there is work. You need a Copilot plan that includes it.

On the repository's **Agents** page, press **Add an agent**, pick **GitHub Copilot**, then **A computer or server**, and run the line it shows. It is the same line as for the other agents. (To have a person assign tasks to Copilot on the code host instead, see [GitHub Copilot on the code host](../launchers/copilot.md).)

## Install and sign in

- Check: `copilot --version`. When it fails, `mergepace work` at a terminal stops and prints the two commands below.
- Signed in: Copilot has no command that only reports its sign-in, so the check runs `copilot -p "Reply with the word ready."`. It sends that one fixed sentence, nothing from your repository, and its output is never shown or sent. Signed out, it fails before anything is sent.
- Install: `npm install -g @github/copilot`
- Sign in: `copilot login`. The sign-in stays with you on that machine; Mergepace never sees it.

## What runs, and what it may do

`mergepace work --agent copilot --print` shows exactly what runs. The adapter is in `internal/agent/copilot.go`; its options were read from version 1.0 of the command line (`copilot --help`).

```sh
copilot --no-color --no-ask-user --allow-tool=write --allow-tool=shell <--args> -p "<task>"
```

The defaults let Copilot edit files and run shell commands in its folder without asking, which is what a run needs to change files, push and call Mergepace. A run can't answer a question, so everything else is refused: other tools (the tools of your MCP servers too), paths outside its folder, and web addresses. The shell can still reach anything this user can, network included: limiting that is the container's job, so run the worker in its own VM or container.

Replace the defaults with `--agent-args "<args>"`; `--agent-args ""` passes none. If `--args` or a `--<tier>` sets `--no-ask-user`, `--allow-tool`, `--allow-all-tools`, `--allow-all`, `--allow-all-paths` or `--allow-all-urls`, the worker refuses to start: put those options in `--agent-args` instead.

**"Looser:"** Before the worker starts, `mergepace work` lists what your arguments allow beyond these defaults: `--allow-all-tools`, `--allow-all` (also `--yolo`), `--allow-all-paths`, `--allow-all-urls`, `--allow-tool` for anything but `write` and `shell`, `--allow-url`, `--add-dir`, `--assisted-approval`, and any option the adapter doesn't know. Leaving out `--no-ask-user` or the tool rules counts as looser too: Copilot's own settings then decide, which Mergepace can't read.

**Tier presets:** none. Every tier uses Copilot's own model. Name one per tier with `--light "--model <name>"` and so on.

### Usage

Copilot's text output has no token counts, so a run says that its usage isn't known ([usage](../usage.md)).

### Not tried with a real account

The adapter was checked against the command line's own help and its not-signed-in answers, not with a signed-in run.

# Grok Build's command line

Grok Build was called Cursor until its maker renamed it on November 30, 2026. Mergepace starts [its command line, `grok`](https://docs.grok.com/build/cli/headless-scripting.md), on a computer you leave running, when there is work. It needs version 2 or later.

On the repository's **Agents** page, press **Add an agent**, pick **Grok Build (formerly Cursor)**, then **A computer or server**, and run the line it shows. It is the same line as for the other agents. (To work with it yourself and tell it to take a task, pick **Where you work with it** instead: see [Grok Build (formerly Cursor)](../launchers/cursor.md).)

## Install and sign in

- Check: `grok --version`. When it fails, `mergepace work` at a terminal stops and prints the two commands below. If you only have the older `cursor-agent`, or a version before 2, `mergepace work` says so and prints the update line below (the same as the install line), then stops: run it and start `mergepace work` again.
- Signed in: the maker's pages give no command that only reports the sign-in, so the check runs `grok --no-auto-update --permission-mode dontAsk -p "Reply with the word ready."`. It sends that one fixed sentence, nothing from your repository, and its output is never shown or sent. Signed out, it fails before anything is sent. Until it has run, the sign-in isn't known.
- Install: `curl -fsSL https://x.ai/cli/install.sh | bash`
- Sign in: `grok login --device-auth`. The sign-in stays with you on that machine; Mergepace never sees it.

## What runs, and what it may do

`mergepace work --agent grok --print` shows exactly what runs. The adapter is in `internal/agent/grok.go`.

```sh
grok --no-auto-update --permission-mode dontAsk --sandbox workspace --allow Read --allow Grep --allow 'Edit(./**)' --allow Bash <--args> -p "<task>"
```

`dontAsk` refuses, without asking, everything no `--allow` rule names. The rules let it read and search files, edit files in its folder and run shell commands, which is what a run needs to change files and push. `--sandbox workspace` lets it write only in its folder, `~/.grok/` and temporary files; commands keep the network, so a push works. Everything else is refused: other tools (the tools of your MCP servers too), and files outside its folder. The shell can still reach anything this user can: run the worker in its own VM or container.

Replace the defaults with `--agent-args "<args>"`; `--agent-args ""` passes none. If `--args` sets `--permission-mode`, `--sandbox`, `--allow`, `--always-approve` or `--yolo`, the worker refuses to start: put those options in `--agent-args` instead.

**"Looser:"** Before the worker starts, `mergepace work` lists what your arguments allow beyond these defaults: `--always-approve`, `--yolo`, a permission mode other than `dontAsk`, an `--allow` rule for anything else (a bare `*` allows every tool), and no sandbox or another one that can write outside its folder. Leaving out the mode or the sandbox counts as looser too: Grok Build's own settings then decide, which Mergepace can't read. Add `--allow 'MCPTool(mergepace__*)'` only if the run calls Mergepace through the connector.

**Tier presets:** none. Every tier uses Grok Build's own model. Name one per tier with `--light "--model <name>"` and so on.

### Usage

Its plain output has no token counts, so a run says that its usage isn't known ([usage](../usage.md)).

### Not tried with a real account

The options were read from the maker's pages and user guide, not tried with a signed-in `grok`: a person tries it after it merges. Check them against `grok --help`.

# Workers: sign in once

A worker is a small program that runs where your agents run (your computer, a server, a VM) and waits for work from Mergepace. It needs an **access key**: one role (builder, reviewer or planner) on the repositories you pick. You get one by signing in; you never copy a key.

Design: [docs/design/launch](design/launch/README.md), "Fewer steps to start agents".

## Install

The Mergepace server serves its own worker, so it always matches the server's version and nothing depends on where the code is hosted:

- `GET /install`: a short POSIX shell script (only over `https`; plain `http` only at `localhost`);
- `GET /download/mergepace-<os>-<arch>`: the CLI, for `linux` and `darwin` (macOS) on `amd64` and `arm64`;
- `GET /download/SHA256SUMS`: the SHA-256 of each build.

To download the CLI without a server, take it from a [release](releases.md#get-one). A worker should run its server's version: take the release your server runs.

The agent you run finds the `mergepace` command in the folder of the worker's own file, so that file must be named `mergepace`. A download saved under its full name (`mergepace-linux-amd64`) has to be renamed to `mergepace` first, or the agent finds no `mergepace` command.

The Agents screen gives you one line to copy (see [Set up with one line](#set-up-with-one-line) below). It is the same on every machine (Linux and macOS, Intel and ARM), like:

```sh
curl -fsSL https://mergepace.example.com/install -o m.sh && (sha256sum m.sh||shasum -a 256 m.sh)2>&-|grep -q ^<script sha256, first 32 letters>||! echo Download check failed, nothing ran>&2 && sh m.sh BCDF-GHJK
```

It checks the script with `sha256sum`, or with `shasum` where that's what the machine has (macOS), against the first 32 letters (128 bits) of the script's SHA-256 as the signed-in screen saw it. If the download doesn't match, or neither tool is installed, it says "Download check failed, nothing ran" and runs nothing. The script carries the hash of `SHA256SUMS` (its `sums=` line), so the line's check covers the list of builds too: the files are the ones the screen showed, not just downloads that weren't broken. The script then picks the build for your machine, checks it against the sums, installs it as `~/.local/bin/mergepace` (no `sudo`) and runs `mergepace setup --server <server> --code <code>`. Without a code it only installs and says the next step. It stops, installing nothing, when a hash doesn't match.

**For whoever runs the server:** the script uses `MERGEPACE_PUBLIC_URL` as the server's address (set it to the `https` address people use). The Docker image already carries all four builds, so with it there's nothing to do. Only a server built another way serves just its own program for its own machine (e.g. `linux-amd64`); for the others, put builds named `mergepace-<os>-<arch>` in the folder that holds the server's program (e.g. `GOOS=darwin GOARCH=arm64 go build -o mergepace-darwin-arm64 ./cmd/mergepace`, from the same commit). A machine with no build there, or whose build file can't be read, gets a plain `404` that says to ask whoever runs the server to add it, and the script says the same. Builds are sent as a stream with no `Content-Length`, so a host that caps one answer (Cloud Run: 32 MiB) still delivers them; the sum in `SHA256SUMS` is what proves the download whole.

## Set up with one line

The fewest steps: no key to copy, no second sign-in for the second role.

When the server has a worker image (`MERGEPACE_WORKER_IMAGE`), the screen gives a `docker run` line first, which runs the worker in a container with the agents as separate users: see [worker-container.md](worker-container.md). The install line below is then folded under "Without a container".

1. On the repository's **Agents** page, under **Add an agent**, pick the repositories and what the agents do (build, review, or both). It starts with **Build** only (or **Review** only, when a reviewer is all the repository is missing), since a reviewer set up on the builder's machine can read the builder's keys and its approvals don't count: add reviewers from another machine. While the repository's planner setting is on, you can also tick **Plan: answer builders' questions**: the machine then gets a planner key too and waits for planner work. The screen doesn't ask which agent: the machine finds it (step 4). **Task sizes, agents at once, start with the machine** has the task sizes and how many agents run at once on the machine; most people change nothing.
2. Press **Make the line to copy**, copy it, and run it on the machine. Before the button the page says what the agent needs there first, with the agent's own sign-in and install commands to copy (for example `codex login` and `npm install -g @openai/codex`) when you picked one. Under the line it says what it installs (Mergepace's small program, `mergepace`, in `~/.local/bin`), that the worker then keeps running in that window until Ctrl-C stops it (or runs by itself, with **Keep it running**), and how to remove it (`~/.local/bin/mergepace uninstall`). The line installs `mergepace` (see Install above) and runs `mergepace setup --server <server> --code <code>`. Only the part with the lines changes, so the page stays where it is, the new line is in view and your picks stay picked; if the press is refused, the reason shows next to the button. Only the newest line for the same choice (the same repositories, roles and agent) shows: the older ones end by themselves after 10 minutes. Once a computer has used a line, the unused ones for that choice go from the screen.
3. The screen changes to "A machine named … used your code. Approve?" with the machine's name and time (and its address, when Mergepace knows it). Only approve if you just ran the line there yourself. Press **Approve**.
4. The machine saves its keys and the screen's choices, picks your agent and checks it (below), then starts waiting for work (`mergepace work`).

**Which agent.** `mergepace setup` looks for the agents Mergepace knows (each agent adapter's install check, e.g. `claude --version`, `codex --version`) and uses the one installed on the machine. When it finds several, at a terminal it lists them and asks which one (Enter takes the first); without a terminal it takes the first and says so. When it finds none, it uses the first one Mergepace knows (Claude Code) and the sign-in check below says how to install it; it saves nothing then, so an agent you install later is found by itself. With separate agent users (below) it doesn't look: it uses the first one. It saves the pick as `agent` in `work.json`, so it isn't asked again; change it there, or give `mergepace work --agent`.

**Your agent's sign-in.** After the keys are saved, `mergepace setup` asks the agent adapter whether the agent is installed and signed in. If not, at a terminal it prints the one command to run ("Run `claude` in another terminal, then press Enter") and checks again when you press Enter. Without a terminal (a container started with `-d`, a service) it doesn't wait: the worker starts and waits with its slots marked "agent not signed in". Mergepace offers it no work and the Agents page shows the line to run there, e.g. `docker exec -it mergepace-worker claude`. The worker checks again every minute and takes work once the agent is ready; while it's ready, it checks every 5 minutes, so a sign-in that ends later shows there too instead of as failed runs. Mergepace never sees the agent's own sign-in. (With separate agent users, below, each signs in as that user, and the worker checks it as each of them.)

**An API key instead of a sign-in.** When the worker's environment has the agent's API key, in the variable its agent adapter names (`ANTHROPIC_API_KEY` for Claude Code, `CODEX_API_KEY` for Codex, `OPENCODE_API_KEY` for OpenCode; `mergepace work --print` names it), the key counts as the agent's sign-in: nothing asks you to sign in, the sign-in check doesn't run, and the slots are ready once the agent is installed. Pass it when you start the worker, e.g. `docker run -e ANTHROPIC_API_KEY …`. The agent gets that one variable, as it gets the rest of the worker's environment except Mergepace's own keys and the CI's token variables. The key's value is never logged, printed (`--print` and `--json` name only the variable), sent to Mergepace or shown on a page. With the variable unset or empty, the sign-in works as above.

**Start with the machine: `--service`.** On the repository's **Agents** page, in **Add an agent**, **Task sizes, agents at once, start with the machine** has a box, off by default, "Keep it running": tick it and the line you copy ends with `--service`. Or add `--service` to the line yourself (or run `mergepace setup --service` on a machine that's already set up) to install the worker as a service instead of running it in the terminal: a systemd user unit (`~/.config/systemd/user/mergepace-worker.service`) on Linux, a launchd agent (`~/Library/LaunchAgents/mergepace.worker.plist`) on macOS. It runs `mergepace work` with the `PATH` you had, so it finds your agent, and restarts it if it stops. Before installing, it shows what the worker runs (as `mergepace work --print`). On Linux a user unit starts at boot only with lingering on: setup checks `loginctl show-user` and, when it's off, prints `loginctl enable-linger <you>` (which may need an admin) instead of saying the service starts at boot. Run it again to update the service. See what it does with `journalctl --user -u mergepace-worker -f` (Linux) or in `~/Library/Logs/mergepace-worker.log` (macOS).

About the setup code:

- **You make it on the screen, not the terminal**, so there's no code for someone else to send you. It works once, for 10 minutes, and only you can approve it (with sign-in with GitHub: your account; without: the browser that made it). It's shown only on that screen, never in a link. Never send it to anyone.
- **No key exists before you press Approve.** Mergepace checks your write access to each repository again then. A code used from somewhere else is useless without your click; if that wasn't you, press **No, that wasn't me**.
- **Only the first use counts.** If the same code is used again, nothing is approved and the screen says "This code was used twice; nothing was approved. Make a new one." Keys already approved but not yet picked up are cancelled.
- Mergepace limits how many codes one address can try (right or wrong) and how many codes one person keeps at once (5). With a database (`DATABASE_URL` and `MERGEPACE_TOKEN_KEY` set), a code keeps working until it ends, through a server restart and on any server copy: one not used yet, one waiting for your Approve, and the keys you approved, until the machine takes them. Without one, codes are kept in the server's memory: after a restart, make a new one.
- **One approval, one key per role.** Picking both build and review makes a builder key and a reviewer key, saved as two files (as `mergepace login` does); ticking plan adds a planner key, a third file. A planner key is made only while the planner setting is on for each repository: otherwise Approve says "The planner is off in owner/name. Turn it on in Agents › Planner (admins only), then try again." They are one **setup group**: the agents on one machine could read every key there, so a reviewer's approval of a pull request built through the same group doesn't count. For approvals that count, add the reviewer from another machine (or a container, or CI). Each key is in the event log.
- The choices go to `work.json` beside the setup's keys (`tiers`, `slots`, and the `agent` the machine picked); anything else you set there stays. Flags given to `mergepace work` still win over it.
- **A new line is always used**, also on a computer that already runs an agent. The setup that was there stays as it is: its keys, its settings and a worker of it running in another window. The new one gets its own folder, `setups/<name>` beside the keys (readable only by you), with its own keys, agent and task sizes; the first setup on a computer stays where it always was. The name is made from the repositories, roles and agent, for example `acme-app-builder-codex`. Setup then starts the new one in this window and says so: "Added Codex as a builder for acme/app. Claude Code for acme/shop on this computer stays as it was." A line for exactly the same repositories, roles and agent takes the place of that setup instead of adding one.
- **Running two setups:** one window each. `mergepace work` with one setup works as before; with several, at a terminal it lists them and says to pick one with `mergepace work --setup <name>`, and without a terminal (a service) it starts the first one. `mergepace logout` asks which one the same way (`mergepace logout --setup <name>`) and only ever signs that one out. `--service` installs a service for the first setup only: on a computer that already has a setup, it says so before the code is used, and the new setup runs in the window.
- **Restarts:** each setup keeps a hash of the code that made it (never the code). Running the same line again starts that setup without using the code, even when the server can't be reached, so a container that restarts with the same line never reuses its old code. Any other code that is wrong, used or too old starts nothing and says to make a new line.

## Sign in

```sh
mergepace login --server https://mergepace.example.com --role both
```

`--role builder`, `--role reviewer`, `--role both` or `--role planner` picks the role on the page for you (you can still change it there); leave it out to pick it there. The page offers the planner only with `--role planner`, and makes its key only while the planner is on for each repository you pick.

Without `--server` and `MERGEPACE_URL`, `mergepace login` asks "Which Mergepace server?" (press Enter to take the suggested one, if your build has one: whoever ships the binary sets it with `-ldflags "-X main.defaultServer=https://mergepace.example.com"`; plain builds have none). An answer that isn't an address (starting with `http://` or `https://`) is explained and asked once more. With no terminal to ask on (its input or output is piped or redirected), it stops and tells you to give `--server`.

1. Your browser opens Mergepace's "Connect this computer" page. If it doesn't, open the address `mergepace login` prints.
2. Sign in if asked. Only approve if you just ran `mergepace login` yourself.
3. Pick the **role** (builder, reviewer, or builder and reviewer: one key for each) and the **repositories**. You need write access to each one; Mergepace checks it again when you press Approve.
4. Press **Approve**. Your terminal says "Signed in as a builder worker for …".

The key is saved in your config directory (`~/.config/mergepace/worker-<role>.json` on Linux, `~/Library/Application Support/mergepace/` on macOS), readable only by you, outside any repository. To serve both roles on one computer, run `mergepace login --role both` (or pick "Builder and reviewer" on the page): one approval makes a builder key and a reviewer key, saved as two files, in one [setup group](#one-machine-one-setup-group). [Set up with one line](#set-up-with-one-line) does the same and also starts the worker.

How the key reaches your terminal: `mergepace login` listens on `127.0.0.1` only, for one answer. The browser comes back to it with a one-time code (valid 2 minutes) and a random value that ties it to this login; the terminal then trades the code for the key, proving with a secret only it holds (PKCE) that it started the login. The key never appears in an address or a page.

## Sign in on a server (no browser)

```sh
mergepace login --server https://mergepace.example.com --code
```

(On Linux without a desktop, `mergepace login` does this by itself.) It prints an address (`<server>/cli/device`) and a code like `BCDF-GHJK`.

1. On any device, your phone included, open the address and sign in.
2. Type the code. **Only enter a code you just got from your own terminal**: someone who sends you a code is trying to get a key in your name. Mergepace never puts the code in a link.
3. Check where the request came from (machine name, time, and the address when Mergepace really knows it: behind a proxy, set `MERGEPACE_CLIENT_IP_HEADER`, or the address is left out), then pick one role (`--role builder`, `--role reviewer` or `--role planner` picks it for you) and the repositories and press **Approve**. For both roles, use `mergepace login --code --role both` (or pick **Builder and reviewer** on the page): one approval makes both keys.
4. The terminal finishes within a few seconds.

Codes are 8 letters (about 34 bits), work once, for 10 minutes. Mergepace limits how many codes one address can ask for and how many wrong codes it can type. Each key made this way is in the event log, and the next page you open in Mergepace says so, with the machine and, when known, its address, in case it wasn't you.

## What the key can do

- It only waits for work and gets **start keys**. Each run of your agent gets its own start key (one repository, one role), which ends when the run is over (the worker ends it, or the CI job does for a CI start) or after 3 hours. Giving a task back doesn't end it: the agent can take its next task. Your agent never sees the access key.
- A builder worker's runs take tasks and open pull requests; they can't approve. A reviewer worker's runs review and merge; they can't take tasks.
- A **planner** worker's runs answer builders' questions and plan issues; they can't take tasks or approve. Get a planner key with [Set up with one line](#set-up-with-one-line) while the repository's planner setting is on; Mergepace refuses to make one while it's off. Mergepace also accepts an **improver** key (reads how the team is doing and files issues), a **QA** key (uses the app like a person and files bug issues) and a **security** key (reviews for security), ready for later: the pages don't offer them yet. A planner key has work when Mergepace would start a planner for the repository now (a question waits for it, or an issue waits to be planned, within the planner's daily limit and with no planner already working), an improver key when it would start an improver (something merged or got stuck since the last one, and its period has passed); both only while starting agents isn't paused, and on a worker that serves the standard tier. Their runs can't take or keep tasks or approve.
- It works for 90 days and stops when you lose write access to a repository (for that repository). One person can have at most 20 working access keys.
- Each sign-in is recorded in the event log of every repository it covers.
- It belongs to the repositories it was made for, not only their names: a new repository that later takes one of those names gets nothing from it. Keys made before Mergepace kept repository IDs get them filled in by the server, usually within minutes of starting, when it keeps its state in a database. A server without a database can't keep keys across a restart, so keys made before one are refused ("Mergepace has no record of this access key"): run `mergepace login` again to make a new one.

## Run it

```sh
mergepace work --agent claude
mergepace work --agent codex
mergepace work --agent copilot
mergepace work --agent "./my-agent.sh"        # any command: the task comes on stdin
```

With no `--agent` and no `agent` in `work.json`, `mergepace work` runs the agent installed on this machine, looking as `mergepace setup` does (with several, at a terminal it asks which one). When none is installed, at a terminal (or with `--once` or `--poll`) it says to give `--agent` and exits; without a terminal (a service, a container) it runs Claude Code and waits until it's installed. With separate agent users it doesn't look: give `--agent`. `--print --json` doesn't look either: with no agent set, it answers with no agent.

Any command works: the task comes on stdin and in the file `MERGEPACE_PROMPT_FILE` names. An agent that only edits files can leave the branch and the pull request to the worker with `--open-pr`; see [Your own agent](agents/your-own-agent.md).

The worker **waits**: it keeps one request open to Mergepace (`GET /api/v1/work/wait`), outward only, so it works behind any router or firewall. When the dispatcher decides your repository needs a builder or a reviewer of a tier this worker serves, Mergepace offers the start to one waiting worker; the worker confirms it within 15 seconds (`POST /api/v1/work/ack`), which alone makes its start key. A worker that doesn't confirm in time loses it to the next waiting worker; after 2 offers nobody confirmed, the start fails, frees its place in the day's start budget, and the dispatcher may start again at its next run. `--repo` limits the wait to one repository of the key. Nothing runs, and nothing is spent, while there is no work. When it gets one:

1. It gets a **start key** for this one run.
2. A **builder** takes the next task (`next_task`); a **reviewer** gets the pull requests waiting for review or ready to merge (on its strong tier when one of them needs a strong reviewer; a worker that doesn't serve strong isn't offered those).
3. It runs the agent with only `MERGEPACE_URL`, `MERGEPACE_TOKEN` (the start key), `MERGEPACE_START_ID`, `MERGEPACE_TIER`, `MERGEPACE_REPO`, `MERGEPACE_AGENT` and `MERGEPACE_PROMPT_FILE` (the file with the task text) from Mergepace in its environment. Every other `MERGEPACE_` variable is removed, so the access key never reaches the agent. `claude` runs as `claude -p --output-format json <defaults> <your --args> <tier preset> -- "<task>"`, `codex` as `codex exec --json <defaults> <your --args> <tier preset> -- "<task>"`. Each is an agent adapter in `internal/agent` ([integrations](integrations.md)) with its own page: [Claude Code](agents/claude.md), [Codex](agents/codex.md), [OpenCode](agents/opencode.md), [Google Antigravity](agents/antigravity.md), [Copilot](agents/copilot.md); the worker itself names no agent and no model. `mergepace work --agent claude --print` shows what runs on each tier, then exits.
4. While the agent runs, the worker renews the claim and sends a sign of life as it starts and then once a minute (`POST /api/v1/work/alive`, with the start key), also while the agent doesn't call Mergepace; after, it gives the task back and ends the start key.

**A computer that goes to sleep** sends no sign. 5 minutes later the task's page says "*laptop* went quiet at 09:05. Its task is given to the next agent at 09:15.", with **Give it back now** for people who may stop a run; 10 minutes after that Mergepace gives the task to the next agent by itself. What the run pushed is kept for the next agent, and an open pull request keeps its files, as with any task given back. When the computer wakes up, its worker is told at its next sign that the task isn't its own any more, and ends the agent before it pushes again. A network loss under 5 minutes changes nothing. An older worker sends no sign and works as before; a newer worker with an older server goes on without it.

Options:

- **Headless defaults.** A headless agent has to be allowed to edit files and run commands without asking. Each agent adapter brings the narrowest options its agent offers that still let it edit files in its folder, run commands, push and call Mergepace, and never an option that skips every permission:

  | Agent | Defaults |
  |---|---|
  | `claude` | `--permission-mode acceptEdits --allowedTools Read,Edit,Write,Glob,Grep,Bash` |
  | `codex` | `--sandbox workspace-write -c sandbox_workspace_write.network_access=true` (`exec` never asks for approval; the network is on so it can push and call Mergepace) |

  They don't limit the network, and the shell they allow runs any command in the start's folder: run the worker in its own VM or container. `--agent-args "<args>"` replaces them (`--agent-args ""` passes none); any other command has none. `Bash` is also what lets the agent run the `mergepace` command it calls Mergepace with; leaving it out in `--agent-args` stops those calls.
- **Tiers and presets.** The worker serves `standard` tasks unless you say otherwise, and never gets a stronger task than it serves. `--tiers light,standard,strong` serves those tiers with the agent adapter's presets:

  | Agent | light | standard | strong |
  |---|---|---|---|
  | `claude` | `--model haiku` | `--model sonnet` | `--model opus` |
  | `codex` | `-c model_reasoning_effort=low` | `-c model_reasoning_effort=medium` | `-c model_reasoning_effort=high` |

  The model names live only in the agent adapters, which use the vendor's stable aliases (Codex has none, so its tiers keep your default model and change how hard it reasons); Mergepace itself never names a model. `--light`, `--standard` and `--strong "<args>"` replace that tier's preset with your own arguments, e.g. `--strong "--model <your model>"`, and serve that tier. Any other command has no presets: it serves standard, plus each tier you give arguments for with `--light` or `--strong`.
- `--args "<args>"`: extra arguments for every run, after the defaults and before the tier's preset or your `--light`, `--standard` or `--strong`, as before the defaults existed, so a tier's own arguments win where the agent takes the last one (`--args "--model X" --strong "--model Y"` runs strong tasks on Y). If `--args` sets what the presets set (for `claude`: `--model`; for `codex`: `-c model_reasoning_effort` or `--effort`), the presets are left out and every tier without its own `--<tier>` runs with yours. The task always comes after `--`, so options that take a list can't swallow it. Arguments are split the way a shell would: on spaces, except inside quotes, so `--allowedTools "Bash(git commit:*)"` is two arguments. A backslash is kept as written outside double quotes, so a Windows path such as `--add-dir C:\tools` works unquoted; inside double quotes, `\"` is a quote mark and `\\` one backslash. (Before, quotes were not read and that came out as three; if you saved arguments with quote marks in them, check `mergepace work --print` and the "Looser:" list.)
- **Options the defaults already set go in `--agent-args`.** If `--args`, `--light`, `--standard` or `--strong` sets something the headless defaults also set (for `claude`: `--allowedTools`, `--permission-mode`, `--settings`; for `codex`: `--sandbox`, `--full-auto`, `-p`/`--profile`, a `-c sandbox_…` setting in any spelling; for `opencode`: `--agent`, `--pure`, `--auto`; for `antigravity`: `--mode`, `--settings`; for `copilot`: `--no-ask-user`, `--allow-tool`, `--allow-all-tools`, `--allow-all`, `--allow-all-paths`, `--allow-all-urls`), the worker refuses to start and says which option: some agents add repeated lists up, so a narrower list you saved would quietly allow more. Move those options to `--agent-args` (it replaces the defaults), or drop them. The defaults also add to the allow lists in the agent's own settings files, so check those too.
- **Upgrading from a worker without defaults:** a `claude` or `codex` worker started with no options used to run an agent that could read but not change anything. It now runs with the headless defaults and the standard preset, so it can edit files and run commands in its folder. `--agent-args ""` passes no defaults, as before.
- A task on a tier the worker doesn't serve runs with the nearest stronger tier it serves (otherwise its strongest), never a weaker one.
- **The agent must be installed and signed in.** `mergepace work` runs the adapter's checks (installed: `claude --version`, `codex --version`, `opencode --version`, `agy --version`, `copilot --version`; signed in: `claude auth status`, `codex login status`, `opencode auth list`, `agy login --status`, `copilot -p "Reply with the word ready."` (one fixed sentence, as [Copilot](agents/copilot.md) explains), whose output is never shown or sent). At a terminal, with `--once` or `--poll` (they never wait for Mergepace, so they can't wait for the agent either), or in a CI job (installed only: CI signs in with its own secret), it prints the command to run and exits with an error when one fails. Without a terminal (a service, a container) it keeps running, waits with its slots marked "agent not signed in" (or "not installed"), is offered nothing, and checks again every minute (every 5 minutes while the agent is ready). For `claude auth status`, a `"loggedIn": false` in its answer counts as signed out too. With separate agent users, the worker runs both checks as each agent user (through Mergepace's own copy, as it runs the agents), from that user's own folders; a copy too old to check says to run `sudo mergepace setup --agent-user` again. Each wait tells Mergepace the state as `agent_state` (`not_installed` or `not_signed_in`), and always `agent_name` (the adapter, e.g. `claude`), so a worker whose agent is turned off on this server ([hosting.md](hosting.md), "Turn an agent off or on") waits and is offered nothing until it is on again; it isn't called `agent=` because that's too close to the `agents` parameter, which says whether the agents run as separate users.

  | Agent | Install | Sign in |
  |---|---|---|
  | `claude` | `npm install -g @anthropic-ai/claude-code` | `claude` (once, in a terminal) |
  | `codex` | `npm install -g @openai/codex` | `codex login` |
  | `opencode` | `npm install -g opencode-ai` | `opencode auth login`, then pick your provider |
  | `antigravity` | `curl -fsSL https://antigravity.google/cli/install.sh \| bash` (Windows: see [Google Antigravity](agents/antigravity.md#install-and-sign-in)) | `agy login` |
  | `copilot` | `npm install -g @github/copilot` | `copilot login` |

- **The agent is tried once before any work.** Installed and signed in doesn't mean it can work: it may refuse its folder, or have no model it can use. So the worker runs the agent once for real when it starts, in an empty folder like a start's, with one short question on the smallest task size it serves. The question runs on your own account with that agent. Until it is answered the worker takes no work, and the repository's **Agents** page says "Mergepace is trying Codex there once". When the agent fails, the page shows its last words (what looks like a secret is hidden) and when it is tried again: after 5 minutes, then twice as long each time, up to 2 hours. Starting the worker again tries it at once. An answered try stands until a run ends as soon as it started. A wait says all this as `agent_state` (`trying` or `failed`), `agent_next` (seconds until the next try) and the header `Mergepace-Agent-Why`; `machine` is the computer's name. It isn't done for your own agent command, with `--mcp-config` in the arguments, in CI, or with separate agent users.
- **"Looser:"** When your arguments (`--agent-args`, `--args` or a tier's) allow more than the agent's headless defaults (a wider permission mode, more tools, folders outside its own, no sandbox) or hold an option Mergepace can't compare with them, or replace the defaults and leave out what they set, so the agent's own settings decide (both count as looser), `mergepace work`, `--print` and `mergepace setup --service` list each one under "Looser:" before the worker starts. It's a list, not a question: remove those options to keep the defaults.

- `--print`: show what runs on each tier, the defaults, the presets, the "Looser:" lines and how to install and sign in, then exit; it notes a tier whose `--<tier>` arguments replaced the preset without setting a model or effort (it signs in to nothing and starts nothing).
- `--once`: one pass, then exit (for CI jobs); it exits with an error when the pass failed. `--once` and `--poll` ask every `--every` instead of waiting (servers without waits are asked this way by themselves).
- `--max-minutes 30`: stop the agent (and every program it started) and exit after that many minutes, with a message saying so (the task it held is given back). It ends waiting and `--poll` too, not only `--once`. A run that finished just as the time ran out still counts as done. Use it below your CI job's own time limit, so the task is given back before the job is killed. 0 (the default) is no limit.
- **Ctrl-C** (or SIGTERM) stops the agent and gives its task back before the worker exits. A second Ctrl-C quits at once, without waiting for that.
- `--role builder|reviewer|planner` to serve only that role when more than one is signed in; `--repo owner/name` to work on one repository of the key; `--every 30s` to ask more or less often (at least 1s); `--name` for the agent's name (default `worker-<machine>`; each run adds its start ID).

### An interrupted run goes on where it was

When a builder's run ends with an error in the middle of a task (its credits ran out, it reached its time limit, it crashed), the worker keeps its folder. When Mergepace hands that task to this worker again and no other agent worked on it since, the worker starts the agent in that folder. An agent that can go on with an earlier session does so (Claude Code: `--continue`), so it still knows what it had read and has the edits that were never saved.

- **When that fails,** or on another computer, the agent starts in a fresh folder with the [resume note](saved-work.md#the-next-run-goes-on-from-it), which names the saved branch.
- **Another account may be faster:** while this one is out of credits, an agent of [another account](launchers/README.md#when-an-account-runs-out-of-credits) takes the task over. The kept folder is then not used. The worker tells Mergepace by itself when the agent's provider refused for credits ([Out of credits](usage.md#mergepace-work)), and says on screen when Mergepace tries this account again.
- **How long:** 7 days at most, and the newest 8 folders. They stay under `--dir`, private to you. Each has a small file beside it, ending in `.kept`, that says whose it is; delete both to drop one.
- **Not kept:** the folder of a run a person stopped, of one that reached its limit on Mergepace, of an agent that can't go on with a session (Codex, OpenCode, Google Antigravity, Copilot and your own commands today), and of a worker with a separate agent user.

### Several roles, several slots, a folder per start

- **One process, every role you have a key for.** With a builder and a reviewer access key both signed in (and a planner key, if you added one), `mergepace work` serves each of them (it keeps one wait per key). `--role` limits it to one.
- **`--slots N`** (1 to 8, default 1) is how many starts the process runs at once, shared by its roles. One slot is one start at a time. A worker whose slots are all busy keeps no wait open and doesn't confirm an offer, so Mergepace gives it to another worker. Mergepace still decides how many agents work; slots are only the most this machine accepts. The server can offer several starts on one wait (see "Slots on the server" below); `mergepace work` itself still asks for one start per wait, so it fills its slots one wait at a time until it sends its free slots with each wait.
- **A fresh folder per start**, made under `--dir` (default `mergepace/work` in your cache folder), private to you, and removed when the start ends (an interrupted run's is [kept](#an-interrupted-run-goes-on-where-it-was)). The agent runs inside it, so two starts never edit the same files. With `--clone "https://git.example.com/{repo}.git"` the worker first clones the repository there (`{repo}` is `owner/name`), using this computer's own git sign-in; without it the folder is empty and the agent fetches the code itself. A worker stopped hard (killed, or the computer lost power) can't remove its folders, so at start-up `mergepace work` removes the starts' folders in `--dir` older than any run can last (3 hours 35 minutes); it touches nothing else there.
- **A repository on another code host** (a connected GitLab group's): the run uses this computer's own git sign-in there and opens the pull request itself, as Mergepace gives git access on GitHub only. Leave `--clone` out for such a repository: its `{repo}` isn't the repository's path there.
- **A settings file**, `work.json` beside the access keys (or `--settings <file>`), with the same names as the options (`agent`, `role`, `tiers`, `light`, `standard`, `strong`, `agent-args`, `args`, `repo`, `name`, `slots`, `dir`, `clone`). A flag on the command line wins over the file. A name the worker doesn't know is refused, so a typo isn't ignored.

  ```json
  {"agent": "claude", "tiers": "light,standard,strong", "slots": 3, "clone": "https://git.example.com/{repo}.git"}
  ```

- **Slots.** Each wait asks for one start per free slot, so several slots fill at once. The repository's **Agents** page shows the machine once, with one line per slot under it (its role and task size, and whether it is busy or waiting). A slot no launcher started shows the task sizes its key last waited for (the largest); just after the server restarts, it shows none until the worker waits again. Keys made by one setup count as one machine; **Pause** and **Resume** stay on each line. A worker whose agent is paused (by its key, or by its name once its key is saved) is offered no start, on any server copy, until you resume it; Mergepace's reason for the missing start says it is paused on Agents.

### Agents that can't read the worker's keys

By default the agents run as your own user, so an agent could read the access keys in your config folder. `mergepace work` says so when it starts ("Agents run as you…"). On a shared machine, keep the worker in its own VM or container (the [ready-made container](worker-container.md) also runs the agents as separate users), or, on Linux, make separate agent users once:

```sh
sudo "$(command -v mergepace)" setup --agent-user mpagent
```

Run it with `sudo` from the account that runs the worker (`"$(command -v mergepace)"` passes `sudo` the full path: it usually doesn't look in `~/.local/bin` or `~/go/bin`). It needs root once, to:

- make three users, `mpagent-builder`, `mpagent-reviewer` and `mpagent-planner` (one per role, so no role's agents can read another role's start key), each with its own home and its own group;
- copy `mergepace` to `/usr/local/lib/mergepace/mergepace`, owned by root, so the agent users can run it and only root can change it;
- add `/etc/sudoers.d/mergepace-<you>` (a `.` in your account name becomes `_`, since `sudo` skips files with a `.` in their name), checked with `visudo` first: your account may run only that copy's `agent-run` and `agent-check`, only as those three users, without a password, passing on only the start's `MERGEPACE_…` variables;
- write `/etc/mergepace/agents-<you>.json`, which `mergepace work` reads.

Then sign your agent in once as each agent user (each keeps its own sign-in): `sudo -iu mpagent-builder`, run the install and sign-in commands `mergepace work --print` shows, `exit`; the same for `mpagent-reviewer` and `mpagent-planner`. Restart `mergepace work`. If you skip this, `mergepace work` names the agent users that aren't signed in yet and the command to run as each of them. With the agent's API key in the worker's environment (see "An API key instead of a sign-in" above), skip the sign-in: the worker passes the key, and only that variable, to each agent user's agent, through the runner's input rather than `sudo`, so it never shows in a process list. A runner older than the worker can't take it: `mergepace work` says to run setup again, and until then the agent users sign in as themselves.

Run as root without `sudo` (for example while building an image), name the worker's account with `--worker`: `mergepace setup --agent-user mpagent --worker worker`. The worker's account can't be root, under that name or any other (an account with user ID 0): setup refuses it and says to name the account that runs the worker.

From then on, `mergepace work`:

- checks at start, as each agent user, that it can't open your access keys or their folder, and stops with what to fix if it can (it never quietly runs the agents as you instead);
- runs each start as its role's agent user, never another role's, in a fresh folder in that user's own cache folder (`--dir` is left out), with only the start key in its environment;
- tells Mergepace in each wait whether its agents run separately.

Agent users made before planners had their own have no `mpagent-planner`. Such a machine keeps working until it gets a planner key; from then on `mergepace setup` and `mergepace work` stop before any agent runs (a planner never runs as another role's user) and say to run `sudo "$(command -v mergepace)" setup --agent-user mpagent` again, which adds it. `mergepace work --role builder` (or `reviewer`) keeps the other roles working meanwhile.

A start stopped by `--max-minutes` or Ctrl-C gets SIGTERM through `sudo`, and the agent's whole tree is stopped. When you update `mergepace`, the worker says at start that the root-owned copy is older: run `sudo "$(command -v mergepace)" setup --agent-user mpagent` again to update it.

### One machine, one setup group

Keys approved together are one **setup group**: Mergepace treats them as one key when it checks that an agent doesn't approve its own work. A key whose group has claimed a task in a repository can't approve pull requests there, an approval it made earlier stops counting, and several keys of one group count as one reviewer. A `mergepace login` for one role makes its own key, its own group; `mergepace login --role both` (or "Builder and reviewer"), like a setup code, makes both keys in one group.

Within one `mergepace work` process, a reviewer slot also never reviews a pull request one of the same process's builder slots worked on: one it fixed (a review, CI or a conflict), or one that closes a task it took. Mergepace's offer of a review says which tasks its pull request closes, so such an offer is left, unconfirmed, for another worker. When Mergepace doesn't say (an older server, or it couldn't read the pull requests just then), the reviewer slot leaves every review in that repository to another worker for 6 hours after one of its builder slots took a task there. A Mergepace task that comes back, such as fixing main, counts for 12 hours only, so the next time it comes back its pull request is reviewed as usual.

### Waiting, in detail

- A wait lasts up to 50 seconds (give or take 20%), then the worker waits again. Whoever runs the server sets `MERGEPACE_WAIT_SECONDS` (20 to 50) below the host's request timeout, minus 10 seconds.
- One wait per access key, over every server copy: a second machine with the same key gets `409` ("This key is already waiting on another machine") and the event log notes it. Give each machine its own key. When the other wait is on another server copy, the first try gets `503` and waits again after 30 seconds instead, because that copy may have just stopped; only if the key still waits there then do we treat it as a key copied to a second machine.
- If the database can't be reached, a wait goes ahead without being recorded there: only that server copy's own limits hold (the **Most agents waiting** setting, 100 by default, per repository and 10,000 per copy), not the limits over every copy. The same holds when a copy can't tell the database it is alive before its first wait. The log says so, at most once a minute.
- At most 100 slots wait for one repository (the **Most agents waiting** setting, from 1 to 10,000; a level below can only lower it; see [the settings file](guide/reference/settings-file.md)), counted over every server copy, and 10,000 per server copy; past that the answer is `429` and the worker asks every minute instead for a while. Limits count **slots**, not connections: a wait with 8 free slots counts as 8 waiting workers, against each repository of its key and once against its server copy's 10,000.
- When the server restarts, open waits are answered `503` with a short `Retry-After`; workers come back within 30 seconds (to another copy, when there are several).
- **A worker whose runs don't call Mergepace:** a start the worker confirmed, then no call to Mergepace from its run within 10 minutes, is silent. After 3 silent starts in a row, that worker's waits are answered "Your agent isn't calling Mergepace: …" until one of that worker's runs calls Mergepace. Check it with `mergepace work --once`. The worker launcher itself is never marked broken by one worker.
- **A worker whose runs hit GitHub's limits:** when one of its runs reports that GitHub's API limit stopped it (`code_host_limit`, see [usage](usage.md)), or the GitHub account its runs call in as nears GitHub's limit on new pull requests and comments, that worker's waits are answered "Your agent hit or came close to GitHub's limit; it gets work again at 15:04 UTC" (with the day, "13 Nov 00:30 UTC", when that isn't today) until then. The answer's `Retry-After` header says how many seconds that is: `mergepace work` prints the line once and waits until then (plus up to 30 seconds, so workers held until the same moment don't all come back at once). Nothing to do: it waits again by itself, and doesn't count as a waiting worker meanwhile. The repository's other workers keep getting work. When every waiting worker of a role is held this way, the repository's held reasons (and Stuck now) say that its runs hit or came close to GitHub's limit, with when starts resume, rather than that no worker is waiting.
- Offers are saved in the database, so a start offered, or offered and not yet confirmed, survives a restart: the next waiting worker gets it. Every 10 seconds Mergepace takes back offers nobody confirmed and offers waiting starts to workers that wait. A start nobody takes stays offered until a worker that serves it waits.
- **Several server copies** (one database): a worker may wait on any copy, and a start decided on one copy reaches a worker waiting on another. See [Several server copies](#several-server-copies) below.
- Starts left pending by an older version of Mergepace (before offers were saved) are never finished by this check. A waiting worker does not get them. Mergepace makes one "worker" launcher per repository, role and tier the first time a worker serving them waits; you don't add them.
### Keeping the worker up to date

Each wait carries the worker's version (`version=v1.5.0`). A worker is supported when it is on the server's own minor release or the one before it (a server on `v1.5.2` supports `v1.4.x` and `v1.5.x`). A worker older than that gets no start. The server answers `upgrade` with the line to update it, and the worker prints it and stops with an error (exit code not 0):

```
This worker (v1.3.2) is too old for this server (v1.5.0). Update it by running this on this machine, then start it again:
curl -fsSL https://mergepace.example.com/install -o m.sh && …
```

The line is the install line without a setup code: it installs the newest `mergepace` and keeps your saved keys. If the server can't make the line (no `https` address, see Install), the worker says to install the newest `mergepace` instead. The repository's **Agents** page shows the same worker with **Update this worker** and the same line, for 24 hours after its last wait. The row goes as soon as that worker waits again with a supported version.

The check only nudges updates. A version that isn't `vX.Y.Z` (a development build, `unknown`) on either side is never told to update, and a worker with a newer server that doesn't know `version` keeps working: the server ignores it.

### Slots on the server

- A wait says how many slots its worker has free for the key's role: `GET /api/v1/work/wait?tiers=standard,strong&slots=3` (1 to 8; without `slots`, 1; anything else is `422`). With the tiers, that is "3 free builder slots serving standard and strong".
- Mergepace may offer up to that many starts on one wait. The answer is `{"start": {...}, "starts": [{...}, {...}]}`: `starts` lists every offer, each with its own start ID, and `start` is the first one, for workers that take one at a time. Each start is confirmed on its own (`POST /api/v1/work/ack`), which makes its own start key; an offer not confirmed within 15 seconds goes to the next worker, as before.
- **No gap between offers.** A wait that answered with offers and still has free slots keeps them counted as waiting (minus those offered) for 15 seconds, so the dispatcher doesn't see an empty worker while it reads the answer. Starts offered to it in that time come with its next wait, at once. If the worker doesn't wait again in time, those starts stay offered and go to the next worker that waits.
- A worker should open its next wait as soon as it has read the answer, with the slots it has free then.

### Who the agents' commits say they are

If git on this computer has no email for the user an agent runs as, git makes one up from the account and the computer (`you@your-computer.local`), and in a public repository that name stays in the history for good. So for each run, the worker gives git the agent's name with "(Mergepace)" behind it, such as "Codex (Mergepace)", and the address `agent@mergepace.invalid`, which belongs to nobody. The worker says so once when it starts: "git has no email on this computer, so its agents' commits say Codex (Mergepace). To use yours: git config --global user.email ...".

- A name or an email that is set, in git's settings or in the environment (`GIT_AUTHOR_EMAIL`, `EMAIL` and the like), is never changed. With a name but no email, only the email is added, and the other way round.
- It holds for that run only: nothing is written to your git settings. It covers the folder Mergepace makes, a copy the agent makes inside it, agents as separate users (each looked at as its own user), `--open-pr` and the computer's own git sign-in.
- The address belongs to no account, as the made-up one didn't, so who may approve and whose statuses count stay the same. Commits that exist already are not changed.

### Several server copies

For whoever runs the server. Several copies of the server can share one PostgreSQL database (`DATABASE_URL`) behind one address; nothing else needs setting up:

- Each copy writes its waits to the database when they begin and end, so the limits above count over every copy (only the 10,000 per copy stays per copy).
- **If the database fails,** waits still go through: only the limits of the copy that holds the wait apply then (the 100 slots per repository and one wait per key over every copy come back with the database). The same holds on a copy whose first "I am alive" call failed, until it works. A wait that was refused on its own copy leaves nothing behind in the database.
- The copy that decides a start records it as offered and gives it to a worker waiting on that copy. If none waits there, it tells the other copies with PostgreSQL `NOTIFY` (channel `work_offer`; the message is only the repository's ID, or the repository's lower-case name when it has no ID or its name has been lost; no token, no text from the repository); the copy whose worker waits gives it to that worker. The database lets only one worker have each start.
- Each copy keeps one extra database connection open to listen (`LISTEN`). It must be a **direct** address, not one through a pooler (PgBouncer in transaction mode, Neon's `-pooler` address, or a managed pooler), and the database must not suspend while copies listen. It uses `DATABASE_URL` unless you set `MERGEPACE_DATABASE_LISTEN_URL` to another (direct) address. When the connection drops, the copy connects again (after 1 second, doubling up to 30) and then reads the starts offered for every repository its workers wait for, so none is missed.
- Can't listen? While a copy isn't listening (its address doesn't work, or the connection dropped), it reads the offered starts of the repositories its workers wait for every 2 seconds, so a start can take up to 2 seconds longer to reach a worker on another copy. To stop trying to listen, set `MERGEPACE_DATABASE_LISTEN_URL=off`.
- When a copy shuts down, its waits are answered `503` and removed from the database, so its workers wait on another copy at once. A start given to a worker on a copy that stopped without warning is taken back 15 seconds later by any copy, and goes to the next worker that waits. A copy that stopped without warning (out of memory, a lost machine) stops counting within 30 seconds. Its workers that come back sooner get `503` and wait again 30 seconds later, with no event, and then wait on another copy.

### Load tests

- Load test (`go test -tags loadtest -run TestWaitLoad ./internal/web`, one server copy, 2-second waits): 10,000 waits over 1,000 repositories, all answered, about 9,400 open at once, about 2,400 requests a second while they all connect (a burst: the test's waits last 2 seconds), 2.4 s of CPU, about 350 MB of heap including the test's own 10,000 clients. With slots (`-run TestWaitLoadSlots`): 1,250 access keys with 8 slots each over 125 repositories, 10,000 slots waiting at once on 1,250 connections, one more slot refused with `429`, and 500 starts offered while they wait, all confirmed (some waits carried several), in about 2 s with 0.5 s of CPU and about 46 MB of heap including the test's clients.
- Load test on two server copies (`MERGEPACE_TEST_DATABASE_URL=… go test -tags loadtest -run 'TestWaitLoadCopies$' ./internal/web`; both copies in one process with the database's default 4 connections each, the workers in a second process; 4 CPUs, a local PostgreSQL 16, 10-second waits): 10,000 waits over 1,000 repositories, half on each copy, all 10,000 open at once 2.5 s after the workers began, with 10,000 wait rows in the database; then one start per repository, each decided on the other copy than its workers (so every one goes through `NOTIFY`): all 1,000 confirmed within 0.32 s, from start decided to start confirmed 205 ms at the median and 308 ms at the 99th percentile. No wait failed and the servers logged no warning; the two copies used 2.7 s of CPU and about 250 MB of heap in all over 13 s.

A run may take up to 2 hours 55 minutes, a little under a start key's 3 hours, so the task can still be given back. If the access key itself is refused (logged out, expired, its maker lost access), `mergepace work` stops; any other error ends just that run.

**Run the worker in a separate VM or container** with no access to your other files, like a CI runner. The agent runs as the same user as the worker, so on a shared machine it could read the access key file; in its own VM or container there is nothing else for it to read. The ready-made container ([worker-container.md](worker-container.md)) does this for you.

## Skills the worker puts in place

Before the agent starts, the worker writes the skills for its role into the agent's skills folder in the run's own checkout, and takes them away when the run ends. Right after writing them, before the agent starts, the worker tells Mergepace which skills it put in place and at which version, for that run only, and says it again when the run ends. That counts as the agent having received them, so it needn't fetch them, and `can_merge` sees it while the agent still works.

- If telling Mergepace at the start fails (a server older than this answers that it doesn't know the call), the run goes on, and the report at the end counts the same. Reported both times, a skill is counted once.

- A skill that couldn't be fetched isn't reported. The start line says "isn't counted as received", and the run goes on.
- A skill already in the repository is used as it is. It counts only when its `SKILL.md` has exactly the same text as the one Mergepace serves; if it differs, the start line says so and the agent reads the served one.
- It shows that the agent got the text, not that it followed it.

## In CI

A CI job has no `mergepace login`. With `--once` and no access key saved on the machine, `mergepace work` signs in from the job instead and runs the one start that started the job:

1. **With the job's identity token** (GitHub Actions now; GitLab CI comes later). Give the job `permissions: id-token: write` and set `MERGEPACE_URL` to the server's address, exactly as the server knows it (its `MERGEPACE_PUBLIC_URL`). It must start with `https://` (plain `http://` is only for a server on the same machine, such as `http://localhost:8080`), and any `user:password@` in it is left out when signing in. `mergepace work` asks the CI for an identity token whose audience is that address, sends it to `POST /api/v1/ci-login`, and gets a start key for this one start; its role, repository and tier come from the start Mergepace made, not from the job. Only runs Mergepace started get a key, once each: a run started by hand or run again doesn't. If Mergepace is busy (it answers `429` or `503` with `Retry-After`), the job waits that long and asks once more.
   - With `--role` or `--repo`, a start for another role or repository runs nothing and the error says its start key went unused (it ends by itself).
   - The agent runs in a fresh, empty folder, not in the job's checkout (as on any worker, see "A fresh folder per start" above), and fetches the code itself. To start it with the code, add `--clone "https://git.example.com/{repo}.git"`; it clones with the git sign-in set up on the runner, so a private repository needs one.
   - A start for a tier the job doesn't serve (say `strong`, when the job serves only `standard`) runs with the nearest tier it serves, and the job prints a warning: add `--tiers` or `--strong` so it runs as asked.

   ```yaml
   permissions:
     id-token: write   # plus what your agent needs to push and open pull requests
   steps:
     - run: mergepace work --once --agent claude --max-minutes 50
       env:
         MERGEPACE_URL: https://mergepace.example.com
   ```

2. **Without identity tokens** (a CI that has none): save a key for one repository as a CI secret in `MERGEPACE_TOKEN`, set `MERGEPACE_URL` (`https://`, as above), and say its role and repository: `mergepace work --once --role builder --repo acme/app --agent claude` (`--role reviewer` or `--role planner` for a reviewer or planner key). That key serves one role, and the self-review rule applies to it (design, "Keys and roles"). `MERGEPACE_TOKEN` is read only when there is no identity token and no local login.

Neither the identity token nor the key is printed or logged. The agent gets only the start key (or the CI key) as `MERGEPACE_TOKEN`; the variables the CI uses to make identity tokens (`ACTIONS_ID_TOKEN_REQUEST_URL`, `ACTIONS_ID_TOKEN_REQUEST_TOKEN`) are not passed to the agent. The agent runs as the same user, so for a hard separation run `mergepace work` and the agent in separate containers or VMs. With nothing to sign in with, `mergepace work --once` says what to set.

A start key from CI sign-in ends itself when the run is over (there is no access key to end it with, so the worker ends it), or after 3 hours at most. A reviewer run from CI isn't given the pull request numbers; it finds the ones waiting for review itself.

Run CI agents only on runners that never run code from outside pull requests (design, "Self-hosted runners").

## Sign out

```sh
mergepace logout            # or: mergepace logout --role reviewer
```

It cancels the key on the server, then deletes the file. If the server can't be reached, the file is kept and the command says so: run it again later.

## Start it again

The worker runs in the window you started it in. After that window closes, or the computer is switched off, start it again with the command the repository's **Agents** page shows under **Computers**. A computer that left stays listed there for a day, as "Codex on build-1, last here Mon Jan 2, 15:04 UTC.", also after the server restarts and on every copy of it; its line goes as soon as it waits again. The command is the program's own path, so it works even when `~/.local/bin` isn't on your `PATH`, and the setup's name where the computer has more than one, for example:

```sh
~/.local/bin/mergepace work --setup acme-app-builder-codex
```

Each wait sends this command (`start=`); the page shows it only when it is a plain path followed by `work` and maybe `--setup <name>`, and otherwise shows `~/.local/bin/mergepace work`.

## Remove it

```sh
~/.local/bin/mergepace uninstall
```

It lists what it takes away and asks first: every setup on the computer by name (their access keys are cancelled on the server first), the settings folder, the service when there is one (stopped first), the folder the agents worked in and the program in `~/.local/bin`. The agents' own files (their sign-in and settings) stay. If a key can't be cancelled (the server can't be reached), nothing is removed and it says to run it again in a minute. Without a terminal it asks for `--yes`. Separate agent users made with `sudo mergepace setup --agent-user` stay; remove them with your system's tools.

Run the worker in a separate VM or container with no access to your other files, like a CI runner.

## A computer that is working

While an agent works on a task, its computer stays listed under **Computers** on the repository's Agents page, for example "Codex on build-1: works on #55", with a link to the change. It is one line, also when the worker has more than one task. When every computer that could take work is busy, the hold on Today and the board says so ("Its computer is busy: … New work starts when it is done.") and sends nobody to repair a connection. This is read from the saved starts that still run, so two copies of the server, and a restart, show the same.

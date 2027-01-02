# Usage reports

Mergepace counts what agents use, in tokens, from reports the agents (or tools running them) send. It never sees prompts or transcripts: a report holds numbers only. Design: [docs/design/usage](design/usage/README.md).

## What a report holds

```json
{
  "repo": "acme/app",
  "report_id": "s-7f3c01a9b2-4e9a1c07d2b85f36-final",
  "start_id": "s-7f3c01a9b2",
  "agent": "builder-a",
  "role": "builder",
  "task": "#42",
  "kind": "final",
  "ended_at": "2026-11-05T10:12:00Z",
  "end": "done",
  "tokens": {"read": 12000, "written": 3400, "cache_read": 88000, "cache_write": 5000, "reasoning": 900},
  "models": [{"model": "a-model-name", "read": 12000, "written": 3400}],
  "cost": {"micros": 412000, "currency": "USD", "estimate": true},
  "steps": 14,
  "source": "claude-p"
}
```

- `repo`, `report_id` and at least one token count are required; everything else is optional.
- `report_id`: make it random for each report (at least 16 random letters or digits; the start ID in front is fine), so nobody can guess it and send a report under it first. It is unique per repository: sending the same report again, from the same sender for the same start, changes nothing. The same `report_id` from another sender (another login, or the server token) or for another start is refused with `409` and isn't saved: send that report again with a new, random `report_id`.
- `kind`: `final` once the run ended, `snapshot` for the totals so far.
- `end`, for a final report: `done`, `no_work`, `run_limit`, `plan_limit` (the agent's own plan ran out), `code_host_limit` (the code host's API limit stopped the run's own calls to it), `budget`, `error` or `other`. With `code_host_limit`, add `resets_at` (an RFC 3339 time, at most a day ahead) when the code host said when its limit resets. Mergepace then starts no more runs with that run's launcher until `resets_at`, or for an hour without it (for a run a waiting worker took, only that worker's access key gets no work, and the repository's other waiting workers keep getting it; when every waiting worker of a role is held this way, the hold says so, `code_host_limit` with the reset, rather than that no worker waits); a later report for the same start with another end lifts that. With `plan_limit`, add `resets_at` (at most a week ahead) when you know when the plan's credits come back: Mergepace then starts one run of that account at that time to see whether they are, or each day when it is more than a day away. Without it, it tries after 30 minutes and then every hour, and once a run calls in, the account's other connections start again too. An agent that can run several providers' models adds `provider` with `plan_limit`: the name of the provider that refused, 1 to 40 characters from `a-z`, `0-9`, `_` and `-` (such as `"provider": "acme"`). Only that provider's connections of the same login wait; without it, only the connection whose run stopped does, unless its agent runs one provider only ([When an account runs out of credits](launchers/README.md#when-an-account-runs-out-of-credits)). Mergepace only compares the name, never shows it, and never asks for or keeps a provider's key. No other end takes `provider`. When both `resets_at` and `plan` say when, `resets_at` counts. No other end takes `resets_at`. A run that can't reach Mergepace says the same with [its last save](saved-work.md#what-it-does): that holds what a report without `provider` holds, for the connection Mergepace started that run through (the whole login only when that connection is gone or can't be read), and a report and a last save about the same stop make one hold. A report with an `end` but without `"kind": "final"` (a snapshot, or a report with no `kind`) is refused: send the end on the final report, with `"kind": "final"`.
- GitHub also limits how many pull requests, issues, comments and reviews one account may create (about 80 a minute and 500 an hour). Mergepace counts them per account from its webhooks, so the agents don't have to report it: once an account reaches 80% of either, launchers whose runs called in as that account through the connector in the last day start nothing new until the count drops, and for waiting workers only the access keys whose runs did. Runs that called in only through the API aren't tied to an account and aren't held this way.
- A count left out is **not known**, which is never the same as 0. A run with no report is "not known" too, never zero.
- Unknown fields are refused with a sentence naming them. Limits: each count 0 to 10¹⁰, up to 8 models, the body at most 16 KB.

## Who may report what

- **A start key** (`mergepace work` runs) reports for its own start only; a report without `start_id` gets it filled in.
- **An agent access key** for the repository, or the server token: a report with a `start_id` is accepted only if that start is one of the repository's starts from the last 9 hours (runs last at most 3 hours, and a start counts until 6 hours after it ended). A report without one counts in its own repository only.
- **A start with an owner** takes reports only from that account: over the connector, or through a key that account made (a start key too). Its owner is the account its run called in as through the connector, when that is the account its launcher runs as (`runs_as`, set when the launcher is added); before that, the launcher's `runs_as` itself. Mergepace keeps the account, not only its login: after a rename the account keeps reporting, and whoever takes the old login can't. A launcher added before Mergepace kept accounts gets its `runs_as` account on first use: Mergepace reads the account that has the login then and keeps it, unless the launcher's earlier runs called in as another account (the login changed hands): then nobody can report for its starts; remove the launcher and add it again with the right `runs_as`. Until GitHub can be read, the start's usage is refused with "try again in a minute". While GitHub has no account with that login, the login is compared. A start that kept only a login (one that called in through the API, say) is its launcher's `runs_as` account, compared by account: another account that has the login now (after a rename) can't report for it. While the account still has that login, its next connector call adds its account to the start. If the launcher runs as another login now, nobody can report for the start. Only when the launcher has no `runs_as` account Mergepace can read (GitHub has none with that login) is the start's login compared. Keys made before keys carried their maker's account can't report for a start whose owner is known by account: make a new key on the repository's Agents page. A connector call from another account than the owner doesn't mark the start at all (start IDs are shown on the board). Calls through an access key still mark it called in, tied to no login, and so does a connector call on a launcher with no `runs_as` (or a removed one). A start whose launcher has no `runs_as` has no owner: any key of the repository reports for it, and the connector can't. Once a start's launcher is removed, its owner can't be read from the launcher any more, so it is what the start kept when its run called in: a start that kept the account it called in as reports only from that account (through the connector, or a key that account made, its start key included); one that kept only a login reports only from whoever has that login (compared by login, as nothing else is left to compare); and one that kept neither (it never called in, or it was only marked called in by a call that named it through the API) takes no reports at all, from any key, its start key included, even if the launcher had no `runs_as` (refused with "its launcher was removed before its run called in"). Starts of the launchers in place report as usual.
- **A stopped run** (someone pressed **Stop this run** on the Agents page, see [Stopping one run](launchers/README.md#stopping-one-run)) reports nothing more: each of its reports, by its agent name or by the `start_id` it names, is refused with "Stopped by a person", so what it spends after the stop isn't counted.
- Agent names are stored in one form: the stable name (start ID removed, trimmed, lower case), the login apart.
- **Ignoring a report**: someone with write access to the repository (checked with GitHub when they press it), signed in with GitHub on Mergepace's pages, can press **"Ignore this report"** on the repository's Report page. The report then counts nowhere: in no number, run or budget, its own repository's included. It stays in the download (`ignored_by`, `ignored_at`) and the event log records who ignored it. Access keys, the server-wide access key and the connector can't ignore a report.

## Ways in

1. `POST /api/v1/usage` with the report as the body. Answers:
   - `202` saved; `200` this `report_id` was already saved (by the same sender, for the same start);
   - `409` this `report_id` was already used in the repository by another sender or for another start: nothing is saved, and the report ends no run and holds no launcher. Send it again with a new, random `report_id`;
   - `422` the report isn't valid (the sentence says why), or its start isn't one of the repository's recent starts;
   - `403` the key is for another repository, a start key reporting another start, a start that called in through the connector as another login, or a start whose launcher was removed before it called in;
   - `429` (with `Retry-After`) more than 600 reports an hour for the repository;
   - `503` "Usage needs a database. Whoever runs this server sets DATABASE_URL.";
   - `503` "Couldn't read <repo>'s usage budgets just now, so the report can't be counted. Send it again in a minute." The report isn't saved; ignoring a report (above) can answer the same.
2. **`report_usage`** (connector tool, write access): the same fields as the body above, numbers only. With a `start_id`, the rule above applies; it needs the start to be the caller's (its launcher runs as them).
3. **`mergepace work`** reports by itself for its `claude`, `codex`, `opencode` and `antigravity` presets (below).
4. **`mergepace usage codex`** for Codex runs outside the worker:

   ```sh
   codex exec --json "<task>" | tee events.jsonl
   mergepace usage codex --repo acme/app --start s-7f3c01a9b2 < events.jsonl
   ```

   It sums the turns' usage and sends one final report (`MERGEPACE_URL` and `MERGEPACE_TOKEN` as for the other commands). An output with no completed turn sends nothing and says so.

## Check it on Set up

The repository's **Setup** has a row, "Agents report their usage". It is done when at least 90% of the runs of the last 7 days reported (a snapshot or a final report with the run's start ID) and, once a usage budget is set at this repository or above it, those runs also sent a snapshot, so Mergepace can see their usage before each of its calls and stop them at the budget. Runs that never called in, and runs that may still be going and haven't reported yet, aren't counted. The row always says "Last run reported: yes (4 minutes ago)" or "no" for the newest run that called in. Otherwise the row is a problem: "Mergepace doesn't know how much 8 of 20 runs in the last 7 days used. Last run reported: no (3 hours ago). Set up the usage report for each agent." Under it, unless every agent of the repository is a worker (`mergepace work`: workers report by themselves, so the steps are only for routines; a hosted routine, a run Mergepace can't place, or no launcher at all shows them), there is one button, **Add the usage report**, for Claude Code. One press opens a pull request in the repository, from the branch `mergepace/usage-report`, that adds the hook as `.claude/hooks/mergepace-usage.sh` and the hook's settings to `.claude/settings.json`. You merge it; Mergepace never does (see [merge-rules.md](merge-rules.md)).

- **Settings are merged, not replaced.** Every key and hook already in `.claude/settings.json` stays; the hook is added once to each of its events, and an event that already runs `mergepace-usage.sh` is left as it is. If the file isn't valid JSON (or not in the form Claude Code reads), nothing is opened and the row says why: fix the file, or merge the snippet by hand.
- **Option B unless your runs reach Mergepace directly.** When the runs of the last 7 days called in through the connector, or none did, the settings set option B (`MERGEPACE_USAGE_MODE=agent`): nothing to change in the environment. When they all called Mergepace's address with an access key, they set option A (`MERGEPACE_URL`, this server's address), and the line under the button says to keep that host in the environment's allowed domains. No access key is ever written into a file.
- **Pressing it again** while its pull request is open updates that pull request instead of opening another. When the default branch already has both files as the button would make them, nothing is opened.
- **Who may press it:** people who may change the setup (the repository's admins). Everyone else sees it greyed, with "Ask a repository admin".
- **When Mergepace can't open it** (the GitHub App lacks Contents or Pull requests write, or GitHub can't be reached), the row says why in one line and opens the steps to copy by hand.

Once that pull request has merged, the runs since the merge decide the row: it turns done when they reported (90% of them, as above), so the next run's report is enough, with no Test to press. Mergepace reads when it merged at most every 10 minutes, while the row is a problem.

The steps to copy by hand sit under **Other agents, or copy the files by hand**: one tab per platform (Claude Code option A and B, `mergepace work`, Codex, other agents), and people who may change the setup get buttons to copy the hook and the settings snippet. Option B sends one final report and no snapshots, so with a budget set it shows as "no snapshots": use option A there.

The steps name this Mergepace server's own address (`MERGEPACE_PUBLIC_URL`, or the address the page is served on), and the snippets you copy carry it: option A's settings snippet sets `MERGEPACE_URL`, option B's sets `MERGEPACE_USAGE_MODE=agent`, and the Codex filter sets `MERGEPACE_URL`. If that address isn't a plain https address (plain http only on this computer), the card says so and shows the example address instead.

**Test** (on the same row, for people who may change the setup) shows the last report stored for the repository, for example "Last report: 4 minutes ago from builder-a, run s-7f3c, about 180k tokens." When none has arrived, it reads `.claude/hooks/mergepace-usage.sh` and `.claude/settings.json` on the default branch and says which step is missing: the hook isn't there, the settings don't run it, they don't set `MERGEPACE_URL` or send to another address, or, when both are in place, the network (the host in the allowed domains and the access key as a network secret). If the code host can't be read, it asks you to check each step.

### When a connection's reports stop

A connection that has sent reports before, and then finishes 10 runs in a row without one, makes one item in **Needs you**: "Get the token reports back", with the date its last silent stretch began and a link to the usage step in Set up. The next report from that connection closes it. A connection that never reported makes no item (Set up's row covers it). Mergepace decides from the saved starts and reports of the last 7 days only; runs that never called in and runs too recent for their report to be here yet aren't counted.

### A connection's size is read from its reports

You don't have to say which size of task a connection is for. While nobody picked one, Mergepace reads it from the model named in the connection's newest usage report: the agent's own presets say which models are light, standard or strong (for Claude Code: haiku, sonnet, opus). Until the first report arrives, and for a model Mergepace doesn't know, the connection counts as standard. A size someone picked on **Agents** stays as it is; picking one later stops the reading.

A strong task never runs on a connection read as lighter. It waits, and Today › Needs you says "1 strong task waits" with one button, **Add a strong connection**.

Once a week of reports exists, **Agents › Builders** may show one line: "Small tasks could run on a lighter model: about N tokens a week". It shows only when light tasks were at least a quarter of the week's builder starts and no builder connection is light yet. N is how many more tokens a run of your connection's size used than a light task's run, times the week's light starts. **Add a light connection** opens Add an agent with a light builder picked; **Dismiss** hides the line for 30 days.

## Estimates on ready tasks

Today's "Up next" shows a task's size only when it matters: a task whose estimate is over the repository's `biggest_task` setting (see Big tasks below) gets one line, "Big task: about 900k tokens. Split it." (its own estimate; "Split it" opens the task on its source). Every task's tier and estimate, for example "Standard task · usually 270k to 900k tokens" (the usual range, rounded; a task with no history reads "about 200k tokens (a guess: no history yet)"), sit behind "Details" on its row. The same list, for a planner or a script, is `GET /api/v1/tasks?repo=owner/name` (see `docs/connector.md`); `too_big=1` lists only the tasks above the repository's `biggest_task` setting, and is empty while that setting is off.

## `mergepace work`

For `--agent claude` (`claude -p --output-format json`), `--agent codex` (`codex exec --json`), `--agent opencode` (`opencode run --format json`) and `--agent antigravity` (`agy -p --output-format stream-json`), the worker reads the agent's output as it runs:

- **Claude Code:** the result's `usage` (input → read, output → written, cache read and cache creation), the per-model breakdown, `num_turns` as steps and `total_cost_usd` as a cost estimate.
- **Codex:** the sum of every `turn.completed` usage. `cached_input_tokens` is part of `input_tokens`, so fresh input is input − cached; `reasoning_output_tokens` is part of `output_tokens`, so written is output − reasoning and reasoning is kept apart (counted once).
- **OpenCode:** the sum of every `step_finish` event's tokens, and the number of steps. Its counts don't overlap, so they are added as they are.
- **Google Antigravity:** the tokens of the last event, `result`, for the whole run. Cached and thinking tokens that the total already counts as input and output are counted once.

**Out of credits.** When the agent's AI provider refuses a run because the account is out of credits or of its allowance (for the session, the day or the week), the worker ends the final report with `plan_limit`, with `resets_at` when the agent said when the allowance comes back, and with `provider` (`anthropic` for Claude Code, `openai` for Codex, `google` for Google Antigravity, and for OpenCode the provider it names, when it is one of its own list). Mergepace then [holds that account's starts](launchers/README.md#when-an-account-runs-out-of-credits) and hands the task to another connection meanwhile. A run refused before it used anything reports 0 tokens. An ordinary "slow down" (too many requests a minute), which the agent waits out, isn't a stop: it ends as `error`, as before. The worker keeps nothing else of the provider's answer: its words, and any key in them, are never sent.

It sends a **snapshot** (totals so far) before each claim renewal when it has any (Codex reports as each turn completes and OpenCode as each step does; Claude Code and Google Antigravity only at the end, so their runs get the final report only) and a **final** report per task once the agent ends, with the start ID, task and role, using the run's start key. Its report IDs are the start ID and a random part made once per run (`s-7f3c01a9b2-4e9a1c07d2b85f36-final`, `…-snap-1`); a report that couldn't reach Mergepace is sent once more under the same ID. For any other agent command nothing is sent (its runs stay "not known"), and the worker says so once when it starts. A report that can't be sent never stops the work: one line on stderr.

## Claude Code

For Claude Code sessions you start yourself (locally, or in a cloud session), a small hook script adds up the session's tokens and sends them. Claude Code gives hooks no token numbers; they sit in the session's transcript on the machine the agent runs on. The script reads only ids, model names, token counts, tool-call counts and times from it. **It never reads or sends message text.**

It needs `sh`, `jq` and `curl`. If one is missing, or anything fails, it exits 0 with one line on stderr, so it never stops the agent (option B's single request below is the one exception). The transcript format is private to Claude Code and may change; the script was tried in a real scheduled cloud run with Claude Code 2.1. If reports stop arriving after an update, check the stderr lines in the hook output.

What it sends:

- a **snapshot** (totals so far) at the end of every turn (`Stop`) and before every Mergepace tool call (`next_task`, `claim_task`, `renew_claim`, `release_claim`, `can_merge`, `approve_pr`);
- the **final** report when the session ends (`SessionEnd`, for any reason, `resume` and `clear` included);
- the subagents' transcripts are added to the session's. Each message counts once, however many times it appears in a transcript;
- `steps` is the number of tool calls; `source` is `claude-code-hook`.

The start ID and agent name come from `.git/mergepace-agent`, which `mergepace work` writes in the run's folder before the agent starts (the agent writes nothing; see [prompts](prompts.md)). A run without that file, such as a scheduled cloud session Mergepace started, names both in its own Mergepace calls: the script reads the `start_id` and `agent` fields of those tool calls (`start_info`, `next_task` and the like) from the transcript, and nothing else of them. With neither, the report has no start ID and counts in its repository only, not for its run. The repository is taken from the `origin` remote; set `MERGEPACE_REPO=owner/name` to override it.

### Set up (both options)

The quickest way is **Add the usage report** on **Setup** (see "Check it on Set up"): Mergepace opens a pull request with both files, and you merge it. For several repositories at once, press **Set up several** on the workspace's **Home**, pick **Token counts** and tick them: each gets its own pull request. By hand:

1. Copy `docs/agents/claude-code/mergepace-usage.sh` to `.claude/hooks/mergepace-usage.sh` in your repository.
2. Merge `docs/agents/claude-code/settings.json` (its `env` and `hooks`) into your `.claude/settings.json`. Each hook has a `timeout`, so a slow Mergepace never holds the agent for long. Its `env` sets `MERGEPACE_URL` to an example address: the copy on **Setup** has your server's address in it, so copy it from there. For option B, replace that line with `"env": { "MERGEPACE_USAGE_MODE": "agent" },` (the option B snippet on **Setup** has it).
3. Commit both files.

### Option A: send directly

The script posts to `POST /api/v1/usage` (see "Ways in").

The settings snippet sets `MERGEPACE_URL` (your Mergepace address).

- **On your machine:** set `MERGEPACE_TOKEN` (an agent access key for the repository) in the environment Claude Code runs in.
- **In a cloud session:** set the environment's network access to Custom, add the Mergepace host, and add the access key as a network secret for that host, so the session never sees it. Leave `MERGEPACE_TOKEN` unset.

When a report can't be sent, the hook prints one line saying why (Mergepace's address not set, not reachable, or refused) and links this page.

### Option B: no network change

Use this when the session can't reach Mergepace's address. Set `MERGEPACE_USAGE_MODE=agent` (option B's settings snippet does) and no `MERGEPACE_URL`. At `Stop`, if the report can't be sent, the script blocks the stop **once per session** and asks the agent to call the `report_usage` tool with the exact report it prints. That costs one short extra turn. (`stop_hook_active` stops it looping.) The report is marked final, so use this where a session ends after one turn, as scheduled cloud runs do. In this option the script sends no snapshots: `PreToolUse` sends nothing, and the report at `Stop` is the final one.

A final report sent through the connector (option B) is not taken as the end of the run, because Claude Code also stops a turn while it waits for something in the background, such as a long test run. The run keeps its claims, its start and its review hand-outs. Mergepace gives them back once the run hasn't called Mergepace for 15 minutes after the report; any call after the report keeps them for their normal length. A final report sent with the run's own access key (the API, `mergepace work`) still ends the run at once.

Option B sends **one final report per session**. Once it was sent (or the agent was asked to send it), later `Stop` and `SessionEnd` events in that session send nothing; the script remembers this with a file `.git/mergepace-usage-final-<session ID>`. Mergepace keeps every report it is sent as its own row (a new `report_id` is a new report), so a second final would count the session twice. If `Stop` never ran, `SessionEnd` sends the final as in option A.

Over the connector the usual rule applies: the start must be the caller's. See "Who may report what".

## Download everything

`GET /api/v1/export` downloads a repository's events, audit log or usage reports as one gzipped file, for your own spreadsheets and scripts:

```sh
curl -H "Authorization: Bearer $MERGEPACE_TOKEN" -o events.jsonl.gz \
  "$MERGEPACE_URL/api/v1/export?repo=acme/app&what=events&from=2026-10-01&to=2026-10-31&format=jsonl"
```

- `repo` (required for `events` and `usage`): owner/name. You need a valid key for the repository (an agent key for it, or the server token); a key for another repository gets `403` and nothing else.
- `org`, or `org` and `project`, instead of `repo`, for a workspace's changes (`what=audit` only): `org` is the workspace's name and `project` the project's ID, as in its page's address (`/w/acme/p/<id>`). It downloads that level's **Everything changed here**, the same as **Download (CSV)** under it in **Download everything** on its **Workspace** page: only from the pages, for whoever may open that page, with each entry's words as it shows them to you (in full for the level's admins; otherwise the first words, and no name of a repository you can't open). Keys get `403`; a level you can't open gets the same `404` as one that doesn't exist. Its rows have the columns of `events` with `repo`, `agent`, `task` and `pr` empty, `kind` saying what changed and `maker` who ("Mergepace" for Mergepace itself), newest first.
- `what` (required): `events` (what happened: claims, pull requests, CI results, merge decisions, and the links between them: a bug issue's "Caused by: #N" line keeps only the number `N`, and a pull request whose text says "Reverts owner/repo#N" is recorded as a revert), `audit` (only the changes and actions of **Report › Changes merged › Everything that happened**: who changed what, kept 400 days, with the same columns as `events`) or `usage` (the reports above). `pulls`, `runs`, `tasks` and `daily` answer `404` "Not recorded yet" until their numbers are written.
- `from`, `to` (optional): a date (`2026-10-01`, UTC) or a time (`2026-10-01T09:00:00Z`). A date as `to` includes that whole day. Without `from`, from the oldest row kept; without `to`, until now. Events count by when they happened (`at`), usage reports by when they were received (`received_at`).
- `format` (optional): `jsonl` (the default; one JSON object per line) or `csv`.

What you get:
- The same fields as the tables, in table order, and nothing else:
  - `events`: `id`, `at`, `repo`, `kind`, `agent`, `task`, `pr`, `detail`, `maker_id`, `maker`, `title`.
  - `usage`: `id`, `received_at`, `repo`, `report_id`, `start_id`, `agent`, `login`, `run` (the hash of the run ID, as hex), `role`, `task`, `pr`, `kind`, `started_at`, `ended_at`, `end_reason`, `tokens_read`, `tokens_written`, `tokens_cache_read`, `tokens_cache_write`, `tokens_reasoning`, `models`, `plan`, `cost_micros`, `cost_currency`, `cost_estimate`, `steps`, `findings_high`, `findings_medium`, `findings_low`, `source`, `ignored_by`, `ignored_at`, `resets_at` (when the limit that ended the run resets: the code host's API limit, or the agent's own plan). Ignored reports are included, with who ignored them.
- Times in UTC (RFC 3339). A value not known is `null` in JSON lines and an empty cell in CSV.
- CSV: a header row, then one column per field. The JSON lists are flattened: `models_1_model`, `models_1_read`, … `models_8_reasoning` (every model a report may hold), and `plan_1_window`, `plan_1_used_percent`, `plan_1_resets_at`, … `plan_4_resets_at`.
- Values are exactly as stored, except in CSV: a text cell that starts with `=`, `+`, `-`, `@`, a tab or a carriage return gets a single quote in front, so a spreadsheet doesn't run it as a formula (numbers and JSON lines are not changed). `detail`, `task` and agent names can hold whatever an agent or a tracker sent: open the CSV as text, or with formulas turned off, if you don't trust what's in it.
- A period with no rows gives an empty file (CSV: the header row only).
- Oldest first (a workspace's changes: newest first). The file is streamed while it is read from the database, a thousand rows at a time, so the server's memory stays small however long the period. If something fails halfway, the download breaks off rather than ending early, so a file that unzips is whole.

Limits:
- On a server that sells plans, `what=audit` (for a repository, a workspace) needs a plan that includes the audit log download. Without one it answers `403`: "acme's plan doesn't include the audit log download. An admin of acme can change the plan on Settings › Plan.", and **Everything changed here** shows that in place of **Download (CSV)**; its entries stay on the page for every plan. A plan that can't be read just now answers `503` with `Retry-After`. `events` and `usage` download on every plan, and a server that sells no plans changes nothing.
- One export at a time per repository, across all copies of the server, and at most one a minute per person (per key's maker; the server token counts as one person). Otherwise `429` (with `Retry-After`): "An export is already running for this repository. Try again in a minute."
- Each server copy streams at most 2 exports at once (each holds a database connection while it runs); a third gets `429` "Too many exports are running on this server. Try again in a minute."
- `503` "Exports need a database. Whoever runs this server sets DATABASE_URL." without a database, or "Couldn't read the database. Try again in a minute." when it can't be read.
- Usage on public repositories is shown only to people with write access (design: "Who sees usage"). Every key that works on the API was made by someone with write access, so the API always allows usage; the Report's download for signed-in people (coming with the Report's Usage section) follows the rule.

## Where usage shows

All repositories shows each group's usage and a "Usage of a merged pull request" column (and, in **This week across all repositories**, the 7-day usage total) for every private repository you can see and every public one you have write access to. When some public repository's usage is left out for want of write access, the note there says "Usage is shown to people with write access." When some runs did not report usage, "Usage of a merged pull request" says how many did ("about 380k · from 52 of 60 runs"), and reads "not known (8 of 20 runs report)" when under 70% of the runs reported; the total's note counts runs the same way. The note on how usage is counted sits there too: it is the closed fold at the bottom of the page.

When a usage budget is set, the total also names the tightest one: the budget with the most of it used, from those repositories and the levels above them, with when it runs out if usage goes on at the pace of the last day (the last hour for a budget of 5 hours or less): "Tightest budget: workspace mergepace, 82% of this week’s · runs out Sun Nov 22, 18:00 UTC at this pace". While Mergepace holds starts in one of them because a budget is used up, the page shows a banner instead: which budget, how much of it is used and set aside, when starts begin again and how many tasks wait, with "See the budget" (the repository's **Agents** page). The amounts of a workspace's budget show only to that workspace's admins and to people who can see all of its repositories; everyone else sees "Held by a shared budget of workspace mergepace; starts again about 14:20 UTC" and no numbers.

The repository's **Agents** page shows the usage budget on the **Budget** row,
under **How much**. Its panel sets or changes this repository's budget:

- **Most tokens**: tokens, such as `500M`. Left empty, there is no budget.
  Under the box, "You used 1.3M in the last 7 days. Text an agent writes
  counts 5 times, text it reads again counts a tenth." says what the
  repository's runs used, from the saved usage reports. It shows nothing when
  usage isn't known.
- **Each**: **Week** or **Day**, how often the budget starts over.
- **When it runs out**: **Hold new work** (the default: Mergepace holds new
  starts until the window resets, and runs already going finish their task) or
  **Only tell me** (nothing is held; agents keep starting).
- A smaller budget, or a first one, saves at once, with **Undo**. A bigger
  budget, **Only tell me** and removing it ask first: every line that gets
  looser is listed after **Looser:**, and nothing is saved until you confirm.
  Undo goes through the same check.
- Only the repository's admins can change it. A budget locked by the workspace
  or server shows **Set by the workspace** and can't be changed, and a budget
  those levels allow only to be made stricter refuses a bigger one and says what
  to do. The panel uses the same checks as the settings API (`usage_budgets`),
  so both give the same answer for the same change.

The panel edits this repository's first budget, a fixed daily or weekly one for
all work. Other budgets in force (this repository's others, and those from the
workspace or server) are listed there too, with where each comes from. A
workspace's budget is changed on its **Defaults** page, under **How much**
([Set limits for every repository](guide/how-to/set-rules-for-a-workspace.md#set-limits-for-every-repository));
the server's, this repository's others, and a budget with a rolling window or a
tier with the settings API for now (see
[Agent tools and API](guide/reference/agent-tools-and-api.md#settings)). A
monthly window isn't offered yet. "Only tell me" (a budget that warns instead
of holding starts) is also `reached` in the settings API: see "When a budget is
reached" below.

**Hours**, also under **How much**, sets when agents may start new tasks. **Agents
may start** offers **Any time**, **Only on work days** (Monday to Friday),
**Only at night** (from 18:00 to 08:00) and **Only in these hours**, with
**From**, **Until**, a button for each day and the **Time zone** the hours are
in. It starts at your browser's zone and you can pick another. The hours are
kept as you picked them, with that zone, so they read the same in January and
in July. The row names the zone ("22:00 to 06:00 every day, Toronto time");
someone in another zone sees the same hours with that zone's name and their own
clock beside them, and where a level above has hours in another zone, both are
shown and both count. If a saved zone can't be read, the row says "No new
starts: the time zone of these hours can't be read" until you pick a zone and
save the hours again. Hours saved before zones were kept stay in universal
time and work as before, and **Change hours** asks once: "Keep 22:00 to 06:00 all
year in Toronto time?". **Yes** keeps them on your zone. **No** keeps them in
universal time, and it isn't asked again. Opening the page changes nothing.
**Undo** puts back the zone too.
A night such as 22:00 to 06:00 runs into the next morning, and the
same hour twice is the whole day. Hours you set before that no one answer says,
such as no new work by day on work days, show in words and stay as they are.
More quiet hours save at once, with **Undo**; fewer ask **Looser:** first.
Hours locked above can't be changed here, and where a level above allows only
stricter ones, yours add to them.

The other limits are rows on **Agents** too. Each panel shows the value in force
and where it comes from, saves what you change, offers **Undo**, and asks
**Looser:** first when a change lets agents do more. A rare value is under
**Changed less often**:

- **Agents at once**: how many agents work; under it, **Agent starts a day**.
- **Limits for one task**: **Take a task back after no news for**, **Longest run** and
  **Review rounds**. Under it: **Most tokens in one run**, **Reviews in one
  run**, **Tasks in one run** and **Biggest task**.
- **Budget**: under it, **Your AI plan limit** (the percent of a plan window at
  which new starts and hand-outs wait, 95 unless set) and **Use what is left
  before the reset**.
- **Planner** and **Improver**: under each, how many runs it gets a day.
- **Merges an hour** is on **Merging**, in **Speed**.

**Biggest task** is an amount of tokens (like 900k) and **Hold a bigger one?**: a
task above it shows "Big task: about 900k tokens. Split it." and, when held,
agents aren't given it. A limit locked by the workspace or server says so and
can't be changed, and one those levels allow only to be made stricter refuses a
looser value. A value Mergepace can't read just now shows as not known, and
nothing is saved until it can be read.

In the **Budget** panel:

- One line for this repository's budget with how much of it is used: "Each week, this repository: about 1M of 5M used (20%)", with a bar. What runs set aside counts as used until they end. The other budgets in force have the same line: "Each week, workspace mergepace: about 4.1M of 5M used (82%)". When a budget would run out before it resets at the pace of the last day (the last hour for a budget of 5 hours or less), its line ends with "· runs out Sun Nov 22, 18:00 UTC at this pace"; a budget that lasts the window says nothing extra. Like the amounts, it shows only to people who see them.
- "Set aside for work in progress by agents Mergepace started: about 600k (2 tasks, 1 review)." while runs Mergepace started still hold part of it.
- What starts are doing now, in one sentence: "Starting normally.", "Holding: the 5-hour budget is used up. Starts again about 14:20.", "Spreading: next start about 15:40.", "Quiet hours until 22:00 UTC.", "Your agents' plan reported 96% of its 5-hour limit used. Starts again at 14:20." or, when the plan limit was reported in another repository of a level that holds all, "A plan limit was reported in workspace mergepace. Starts again at 14:20."
- The limits each run has: "Each run: at most 180 min, about twice what it set aside, 5 reviews." When most tasks per run is set (3 unless changed), the sentence ends with it: "Each run: at most 180 min, about twice what it set aside, 5 reviews, 3 tasks for builders."
- "Change budgets", for people who may change the settings at the level that sets one, with that level ("from workspace mergepace"). For a workspace it opens the usage budget on its **Defaults** page.

Who sees what:
- Usage here follows the same rule as the Report: a private repository's usage and budget amounts show to anyone who can see the repository, read access included; a public repository's only to people with write access. Others see "Usage budget" and "Usage is shown to people with write access." Only the repository's admins can change the budget.
- A budget set for a workspace shows its amounts only to that workspace's admins and to people who can see all of its repositories (a server's, only to whoever runs the server). Everyone else sees "Workspace mergepace has a weekly budget (amounts shown to its admins)." and, while it holds starts, "Held by a shared budget of workspace mergepace; starts again about 14:20", with no numbers.

"from 52 of 60 runs" is one count everywhere: the runs of the last 7 days that reported usage out of all runs, the same on Set up, All repositories, the Report (its Usage section says "last 7 days" beside it, whatever period the other numbers cover) and the Agents page.

Each launcher on **Agents › Connections** also says whether its runs report their usage: "Reports usage: yes, last report 10 minutes ago · from 52 of 60 runs, last 7 days", or "Not known: set up the usage report", which leads to the **Setup** row "Agents report their usage". While a budget is set, a launcher whose runs report only when they end also says "This agent doesn't report before each call, so its runs can only be stopped by time."

## When starts wait

Starts wait while a usage budget, quiet hours or a reported plan limit holds them. Mergepace shows the start as held on the repository's page, and starts again on its own when the budget frees up, quiet hours end or the plan window resets.

**Near a plan's limit, agents finish work instead of starting it.** From 80% of a plan window no new big task (one for a strong agent) starts or is handed out, and smaller ones go on. From 90% no new task starts at all: what is left goes to fixing, reviewing and merging the work in progress. At **Your AI plan limit** (95 unless set) everything stops until the window resets. The percentage is the one your runs report. When none reports it, Mergepace works it out from the tokens your runs reported in the 5 hours before earlier stops at the limit, in the last 14 days (the middle of the newest three). With neither, nothing changes. The repository's page says why a start waits: "The plan's usage limit is 80% used: no new big task starts until 14:20, so the work in progress can finish."

Agents that ask for a task (`next_task` and `claim_task`) wait the same way, with the same reasons (`usage_budget`, `usage_pace`, `quiet_hours` or `plan_limit`). The agent waits, and Mergepace hands it a task when the budget frees up. You don't need to do anything.

Starts also wait once the repository's **Agent starts a day** are used up (the last 24 hours; 24 unless changed). The repository's **Today › Needs you** then says "No more agent starts today: 24 of 24 used. Raise “Agent starts a day” on Agents › How much.", linked to that part of the **Agents** page, and the connector's `repo_status` says the same line under `held`. The numbers are the ones the Agents page shows, read from the database, so every Mergepace server copy says the same. A start is allowed again once the oldest one is a day old; to allow more now, raise **Agent starts a day** (**Agents › Agents at once**, under **Changed less often**). At its most (100,000) the line says to wait instead.

**Agent starts a day** and **Reviewers at once** are kept with the other settings for each repository and workspace. A value a repository saved before they moved there is kept: Mergepace moves it to the repository's own settings the first time it reads them, once, and the setting's history says "Moved from this repository's saved settings." A value set there since, or "use the level above's", is never written over, and neither is a lock or an "only stricter" value from the workspace or server.

**Reviewers at once** is the most reviewers working at the same time, and **Reviews in one run** is how many pull requests one reviewer looks at before it stops (5 unless changed). Mergepace starts one reviewer for every few waiting pull requests, not one each: with 7 waiting and 5 reviews per run, two reviewers start, even if **Reviewers at once** is 4. A pull request that waits for a reviewer that is already working says so on the repository's page: "2 reviewers at work in acme/app review up to 5 pull requests each: #12 waits for one of them." Nothing for you to do: it is reviewed when one of them gets to it, or a new reviewer starts once more pull requests wait. If Mergepace can't read **Reviews in one run**, it starts one reviewer for each waiting pull request, up to **Reviewers at once**.

### When a budget is reached

A usage budget holds new starts and hand-outs when it is full: that is the default. A budget can instead only tell you. Set `reached` on the budget (in `usage_budgets`, in the settings API) to:

- `hold` (or leave it out): new starts and hand-outs wait until the budget frees up, as above;
- `notify`: "only tell me". Nothing is held for that budget: agents are started and handed tasks as before, runs still count against it. When the budget is full, one line (for the budget's window) tells you on the repository's Needs you, in the digest and on the workspace page, and goes away when the window resets or the budget is raised.

Quiet hours, the plan limit and the other budgets still hold as before; a budget set to `hold` next to one set to `notify` still holds. Any other value, or one Mergepace can't read, counts as `hold`, and the settings API refuses to save it.

"Only tell me" counts as **looser**: saving it where the budget held before lists it under **Looser:** ("it only tells people when it is reached, and no longer holds new starts") and asks first. A level above (the workspace or server) can lock budgets or allow only stricter ones, as for any budget. A budget added at a level below never loosens one above it.

### Quiet hours and time zones

Quiet hours are saved at each level (server, workspace, project, repository) with the time zone their hours are on. In the settings API, `quiet_hours` takes the hours of each weekday (`mon` to `sun`, hours 0 to 23) and an optional `zone`, a place's name such as `Europe/Paris`:

```json
{"zone": "Europe/Paris", "mon": [22, 23], "tue": [0, 1, 2, 3, 4, 5]}
```

Without a `zone` the hours are universal time (UTC), exactly as saved before, and give the same answers. A zone Mergepace doesn't know is refused when you save it ("Pick one from the list, such as Europe/Paris."). If a saved zone can't be read later, that level's time counts as quiet all day, so nothing starts.

Each level's hours are checked on that level's own clock at the moment of the decision, so 22:00 stays 22:00 all year, and the night the clocks change is right. It is quiet when any level is quiet: a level below can add quiet time in its own zone but never takes any away. The time quiet hours end, shown on pages and told to agents, follows the same clocks, also with two levels in different zones.

**Looser:** compares what the hours mean, not how they are written. A change that frees any time in the coming year that was quiet before is looser, also when the new hours are on another zone. Locks work as before.

## Tasks set aside after too many review rounds

A task can bounce between a builder and its reviewers for ever. After **Review rounds** (**Agents › Limits for one task**; 3 unless changed) review rounds on a task's pull requests (a round is defined below), Mergepace sets the task aside:

- no builder is started for its requested changes (Today's Needs you lists it as "#40 Needs a person or a split: 3 review rounds", and the repository's page says "#40 had 3 review rounds (the last on #812), so it is set aside: no builder is started for it until a person hands it out again.");
- `next_task` doesn't hand it out: agents get another task, or `no_free_task` when nothing else is free. It is recorded as `task_held review_rounds`, and Up next shows it waiting for a person;
- `GET /api/v1/alerts` lists it as a "Too many review rounds" alert (`too_many_review_rounds`) until it is handed out again or done.
- its open pull request no longer keeps other work waiting: while the task is set aside, the pull request holds none of its files, so `next_task` and `claim_task` can give those files to another task. Up next and `in_flight` in the repository's status show it as "set aside: its files are free" (`set_aside`). The pull request stays open, and when the task is handed out again it holds its files again from the next read. If Mergepace can't read the review rounds just then, it keeps holding them.

A review round is one commit of the task's pull request that gets requests for changes: several reviews asking for changes on the same commit count as one round, however many times Mergepace reads them, and the next round starts when the builder pushes a new commit and a review asks for changes on it. The fix-main task isn't counted. The count is kept in the database, so a restart or another server copy sets aside the same tasks; a server without a database counts nothing.

What to do: read the reviews, then fix the pull request yourself, split the task into smaller ones, or hand it out again. While a split is proposed, the task's item under Needs you on Today has three choices: **Apply split** (an admin opens the planner's smaller tasks, closes the pull request and closes the task), **Hand it out again**, and **Close** (an admin sets the split aside). **Hand it out again** starts the count over, and only a person with write access to the repository, signed in with GitHub on Mergepace's pages, can press it (`POST /r/{owner}/{name}/tasks/hand-out-again` with the task, for example `task=#40`). An access key, an agent or the connector can't, and editing the task's text doesn't reset it.

Where the repository has switched label writes on (`tasks.create_label: true` in its own `.mergepace.yml`) and the GitHub App has "Issues: write", Mergepace also adds the label `agent-needs-person` to the task's issue, once, and takes it off when the task is handed out again. Otherwise nothing is written to GitHub.

## Big tasks

Set them in **Agents › Limits for one task**, under **Changed less often**
(**Biggest task**), or with the settings API, as the `biggest_task` setting, for a repository (`?repo=owner/name`) or a project (`?project=`), or a workspace (workspace) at `/api/v1/workspaces/{slug}/settings/biggest_task`. Read it first with `GET /api/v1/levels/settings/biggest_task?repo=owner/name` and send back the `version` you read:

```
PUT /api/v1/levels/settings/biggest_task?repo=owner/name
{"value": {"amount": 500000, "hold_big": true}, "version": 3}
```

`amount` is the limit in tokens: a task whose estimate is above it shows "Big task: about 900k tokens. Split it." on Up next (see "Estimates on ready tasks" above). `hold_big: true` also makes `next_task` skip such a task (`task_held too_big`) and hand out another, or answer `no_free_task`; Up next shows it waiting for a split. Leave `hold_big` out to only show the line. Split the task into smaller ones, or raise the limit. Both are off by default. The settings API is described in [Agent tools and API › Settings](guide/reference/agent-tools-and-api.md#settings).

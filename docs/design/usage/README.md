# Usage: collect, measure, estimate, budget (design amendment, 2026-10-31)

> **Amended 2026-11-20** (owner; docs/design/ui, "Layout (amendment, 2026-11-20)"): the budget's one home is **Agents › How much** (Team › How much after launch), not a separate Budget block. On screen it shows one budget (amount; each day, week or month; when it's reached: hold new starts or only tell me; a preview of when it runs out). The other budgets this design allows (up to 4, rolling or fixed windows, tier, reserve, spreading) and the per-run limit sit under **More budgets** in the same card. "Only tell me", a bigger budget and removing one ask "Looser:" first. Coverage is always shown with the number ("from N of M runs") over **the last 7 days**, everywhere (owner, 2026-11-20, #3092); Setup adds "Last run reported: yes / no (when)".

Owner requests (owner, 2026-10-31):
- 21:39: "I would like us to be able to evaluate consumption and estimate consumption so we can dispatch and schedule at better rates."
- 21:39: "We need to collect as much stats as possible."
- Later the same evening: think about what to **get** (collect), **add** (estimates, alerts, comparisons, forecasts) and **limit**.

This is an amendment under the design freeze, at the owner's explicit request. It adds no new product: it extends the stats design (where the time goes) with where the **usage** goes, and the launch design (who starts) with **how much** may be started.

**Why a note of its own.** It touches three approved designs at once: stats (events, rollups, suggestions), launch (the dispatcher's stop conditions) and projects (settings at every level). Putting it all inside `docs/design/stats/README.md` would make that note about 700 lines and mix time with usage. So the full design is here; the stats, launch, projects and UI notes each get a short "Usage" section that points here and lists what changes in them.

> **Amended 2026-11-07** (docs/design/hosts): projects may hold repositories from several organizations; budgets still resolve per repository chain (repository › project › its organization › server).

## Problem

Agent runs cost the owner real usage (a Claude plan's 5-hour and weekly limits, or API spend), but Mergepace counts only starts and runs. It can't say which tasks, reviews or agents use the most, how much a merged pull request costs, how much went on work thrown away, or whether a light agent is good enough. So the dispatcher can't plan: it may burst through a plan's 5-hour limit at 10:00 and leave the agents stuck until 15:00, or start a big task with too little left.

And most of the facts that would answer this aren't recorded yet. Every day without them is history lost.

## Who has it

- The owner of a few repositories run by agents on one Claude plan (today: the maintainer).
- Later: a team lead paying for several plans or an API key across projects, who needs a weekly budget per project.

## In and out of scope

In:
1. **Collect** broadly from day one: every fact below, recorded raw before any screen uses it, kept long enough to learn from, and downloadable.
2. **Measure**: agent-agnostic usage reports per run, tied to the start ID, agent, task and pull request; runs that report nothing are "not known", never zero.
3. **Evaluate**: usage per task, pull request, review, role, tier, agent, day; per merged pull request; on work thrown away; tier comparison; four suggestion rules; alerts.
4. **Estimate**: before a start and before each hand-out, from similar past work, with plain arithmetic (medians and percentiles), a confidence and a fallback; accuracy tracked; a forecast for each budget.
5. **Limit**: usage budgets per window at every level, per tier; quiet hours; per-run limits; a cap on review rounds per task; a warning (or hold) for tasks estimated too big. The dispatcher and `next_task` obey them, and budgets are reserved atomically.

Out:
- AI on Mergepace's side. Every number is arithmetic over recorded facts (AGENTS.md).
- Reading prompts, transcripts' text, code, diffs, titles, issue or review text. Usage reporters read the agent's own logs **on the agent's machine** and send numbers only.
- Billing, invoices or computing money. If an agent reports its own cost estimate, it is stored and shown as the agent's estimate; Mergepace never prices tokens itself.
- Reading a plan's remaining usage from a vendor (no public API exists, see Facts). Budgets are owner-set.
- Stopping a run from outside. Mergepace can only refuse to start or hand out work and tell a run to stop at its next call; that is why budgets carry a bound (below).
- Anything that loosens a merge rule, a risky-files line or a tier choice to save usage. Limits only ever stop or slow work.

Success measure: on this repository, one week after the Claude Code reporter is set up:
1. 90% or more of runs started by Mergepace have a usage report;
2. the Report shows usage per merged pull request and the share spent on reviews, and the owner agrees with them;
3. with a 5-hour budget set and the hook sending a snapshot before each call, **no start or hand-out is made unless its reservation fits** (checked in the database at that moment), and every window ends within the bound stated under "How far over a budget can go" (including usage reported by runs without a start ID);
4. task estimates fall inside their shown range for at least 60% of tasks.

## Facts this design rests on

Checked on 2026-10-31 against official documentation where it exists. "[check]" marks what could not be confirmed and must be tested before the step that relies on it is built.

**Claude Code**
- Every hook receives `session_id`, `transcript_path`, `cwd` and `hook_event_name` on stdin; no hook input carries token or cost numbers. `SessionEnd` hooks share a 1.5-second budget unless a longer per-hook `timeout` is set (up to 60 s). Source: [Hooks reference](https://code.claude.com/docs/en/hooks).
- `SessionEnd`'s `reason` values include `clear`, `resume`, `logout`, `prompt_input_exit` and `other`. Source: [Hooks reference](https://code.claude.com/docs/en/hooks).
- `Stop` input adds `stop_hook_active` and `last_assistant_message`; `SubagentStop` adds `agent_transcript_path` (subagents' transcripts are separate files). Source: a secondary page, [claude-hookwatch schema](https://pablolion.github.io/claude-hookwatch/reference/hook-stdin-schema.html), because the official page was too long to read in full. [check] the field names, and that `Stop` fires at the end of every turn, in a real run.
- Hooks in a repository's `.claude/settings.json` load (committable, "Single project"). In cloud sessions on Anthropic-hosted environments, "Claude Code runs hooks from the repository" and the repo's hooks carry over "in a session with one repository". Scheduled tasks run as cloud sessions. Sources: [Hooks reference](https://code.claude.com/docs/en/hooks), [Cloud environments](https://code.claude.com/docs/en/cloud-environments.md), [Claude Code in the cloud](https://code.claude.com/docs/en/claude-code-on-the-web.md).
- Cloud network: the default **Trusted** level allows only allowlisted domains (package registries, GitHub, cloud SDKs); other hosts need **Custom** with the host listed. MCP connector traffic doesn't go through the allowlist. A **network secret** attaches a header (such as `Authorization: Bearer …`) to requests for its host, outside the sandbox. Source: [Cloud environments](https://code.claude.com/docs/en/cloud-environments.md). So a hook that POSTs to a Mergepace server needs that host in a Custom allowlist; an agent calling Mergepace's MCP connector needs nothing.
- The transcript is JSONL; assistant lines carry `message.usage` (`input_tokens`, `output_tokens`, `cache_creation_input_tokens`, `cache_read_input_tokens`), one message can appear on several lines (deduplicate by `message.id`), and the format is private and may change. Source: [aident.ai guide](https://aident.ai/blog/claude-code-jsonl-token-usage) (secondary). [check] in each Claude Code version the reporter supports; `message.model` [check].
- `input_tokens` excludes cache reads and writes (the status line's total input is `input_tokens + cache_creation_input_tokens + cache_read_input_tokens`). Source: [Status line](https://code.claude.com/docs/en/statusline).
- The status line receives `rate_limits.five_hour` and `rate_limits.seven_day` (`used_percentage`, and `resets_at` in Unix epoch seconds) for claude.ai Pro and Max subscribers, after the first response, plus `cost.total_cost_usd` (a client-side estimate) and `session_id`. Source: [Status line](https://code.claude.com/docs/en/statusline). Whether a status line runs at all in non-interactive or cloud scheduled runs: [check] (probably not, so plan windows are optional in reports).
- `claude -p --output-format json` returns `total_cost_usd` and a per-model cost breakdown (client-side estimates), with session ID and usage; `--max-budget-usd` caps a run; without `--bare`, `-p` runs the project's `.claude/settings.json` hooks. Source: [Run Claude Code programmatically](https://code.claude.com/docs/en/headless.md).
- Scheduled tasks (formerly routines) "draw down subscription usage the same way interactive sessions do". Hourly limits: 100 scheduled runs per account; 30 per task shared by Run now and API fires; 100 API fires per account; none has overage. At the subscription limit, runs are rejected until the window resets unless usage credits are on. Source: [Scheduled tasks](https://code.claude.com/docs/en/routines.md). What the fire endpoint answers when the subscription limit is reached: [check].

**Claude plans**
- A session limit "resets every five hours" from the first message; weekly limits reset "at a fixed time each week that is assigned to your account"; Claude Code and chat count toward the same limits; usage is shown in Settings > Usage. No API to read remaining usage is documented. Source: [How do usage and length limits work?](https://support.claude.com/en/articles/11647753-how-do-usage-and-length-limits-work). How the limits weigh cache reads against output: not published [check].

**Codex**
- `codex exec --json` prints JSON Lines events: `thread.started` (with `thread_id`), `turn.started`, `turn.completed`, `turn.failed`, `item.*`, `error`; `turn.completed` carries `usage` with `input_tokens`, `cached_input_tokens`, `output_tokens`, `reasoning_output_tokens`. Source: [Codex non-interactive mode](https://developers.openai.com/codex/noninteractive). Whether `cached_input_tokens` is part of `input_tokens` and `reasoning_output_tokens` part of `output_tokens`: [check] (the sample, 24,763 input with 24,448 cached, suggests "part of").

**Everything else** (Aider, Cursor, Copilot, Jules, a person): assume no usage report. Their runs are "not known".

## Words on screen

Follows docs/design/ui/README.md and the stats design's table, plus:

| In the code | On screen |
| --- | --- |
| tokens (weighted) | **usage**, written as "about 120k tokens". Every usage section starts with one line: "Usage is counted in tokens, the units AI agents are measured in (about 4 characters of text each). Numbers come from your agents' own reports." |
| input / output / cache read / cache write | read / written / re-read (cached) / saved to cache, only under "Details" |
| budget window | "every 5 hours", "each day", "each week (resets Monday 09:00 UTC)" |
| reservation | "set aside for work in progress" |
| unknown usage | "not known (this agent doesn't report its usage)" |
| assumed | "counted as about 200k until it reports" |
| tier | "light", "standard", "strong" with #82's labels |
| hold codes | the sentences in "Limits" below |

Numbers: under 1,000 as is; then "12k", "1.2M"; always "about" for estimates.

## 1. Collect: record broadly, from day one

The first build steps only **record and keep raw facts** (build order U1 to U6, plus the stats design's steps 3 to 6, which also only record). Screens come later; the history starts piling up at once.

### What is recorded today

From `internal/events/events.go` and `internal/store` (events kept 180 days; the in-memory log batches writes and may drop events when the database is down, counted by `Written`):

| Kind | Fields kept | From |
| --- | --- | --- |
| `claim_granted`, `claim_released`, `claim_expired`, `claim_done` | agent, task | the lease store |
| `pr_opened`, `pr_reopened`, `pr_merged`, `pr_closed` | PR, account, `agent`/`person` + branch, first closing task | `pull_request` webhook |
| `ci_passed`, `ci_failed` | PR, workflow name (no times; cancelled and skipped runs dropped; GitHub Actions `workflow_run` only) | webhook |
| `merge_check` | PR, verdict when it changes | the merge rules check |
| `can_merge` | PR, `yes`/`not_yet` when it changes (agent name is "" from the API) | API, MCP |
| `approved` | PR, agent, commit | `approve_pr` |

Also stored: active claims (`leases`), approvals (30 days), stored replays, access keys with last use, repository settings.

### What is missing, and where it gets added

Legend for "Who": **M** = Mergepace sees it itself (code host, its own API); **A** = only an agent's report gives it.

| Fact | Who | Added by |
| --- | --- | --- |
| Usage per run (tokens by kind, model, cost estimate, plan window) | A | U1, U2, reporters U4, U5 |
| Starts, call-ins, fire answers (incl. 429), run IDs | M | #42, #58, #59 |
| Tier of each start and each task handed out | M | #82 (recorded in U3, after #82) |
| Run end and why (done, no work, run limit, plan limit, budget, error) | A, else M infers | U2 (report), U7 (inferred) |
| Tool or step count per run | A | U4, U5 |
| Pushes with head, PR size (lines added and removed, files, commits) | M | U3 (from the webhook payload, no extra read) |
| Test runs: name, conclusion (incl. cancelled), minutes, on PRs and main | M | U3 (replaces `ci_*` detail; stats step 5) |
| Reviews: approved / changes asked, per head | M | stats step 5 |
| Review findings count and severity | A | U2 (optional on the report and the "Review on" line) |
| Merge decisions with deciding line | M | stats step 3 |
| `next_task` answers, tasks held, tasks seen | M | stats step 6 |
| Holds: start budget, usage budget, pace, quiet hours, plan limit (`start_held`); run limit, review rounds, too big, budget (`task_held`) | M | stats step 14, U13, U14 |
| Reservations and assumed usage | M | U12, U13, U14 |
| Task closed without a pull request, as duplicate or not planned | M | U3 (issue `closed` with `state_reason`) |
| Task needed a question (a "question" label set while ready) | M | U3 (label events; label is a setting, default `needs-design`) |
| Reverts (`Reverts owner/repo#41` line GitHub writes in a revert PR) | M | U3 (number only) |
| Bugs that point back (`Caused by: #41` line on an issue) | M | U3 (number only; see the questions) |
| Files changed vs the task's Paths | M | U3 (changed paths from the router's file cache, compared at `pr_opened` and `pr_merged`) |
| Estimate shown at hand-out | M | U10 (kept on `claim_granted`) |

### Every metric, in one table

"Exists" = recorded today. Retention is proposed under "Data".

| Metric | Source | Who | When recorded | Kept | Exists |
| --- | --- | --- | --- | --- | --- |
| Tasks taken, given back, ran out, done | claim events | M | on each claim change | raw 400 d | yes |
| Pull requests opened, reopened, merged, closed | `pull_request` webhook | M | on the event | raw 400 d | yes |
| Test result per workflow on a PR | `workflow_run` | M | on completion | raw 400 d | yes (no times) |
| Merge check verdict | check run | M | on change | raw 400 d | yes |
| Merge question answers | `can_merge` | M | on change | raw 400 d | yes |
| Approvals through Mergepace | `approve_pr` | M | on call | raw 400 d | yes |
| Starts, call-ins, fire answers, 429s, time of day | launcher runner | M | per start | 400 d | planned (#42, #59) |
| Tier per start and per task | dispatcher, router (#82) | M | per start / hand-out | raw 400 d | no |
| Run wall time: setup (start to first call), working (claim to PR), waiting for tests | starts, claims, `pr_phase` | M | rolled up | 400 d | no |
| Run end reason | report, else inferred | A / M | run end | 400 d | no |
| Tokens read, written, re-read, saved to cache, reasoning; model; cost estimate | usage report | A | snapshots and end of run | raw 400 d | no |
| Plan window used % and reset | usage report | A | when the agent knows it | raw 400 d | no |
| Tool or step count | usage report | A | end of run | raw 400 d | no |
| Reservations, their releases, and assumed usage | dispatcher runner, router, stats worker | M | per start / hand-out / report / run end | 400 d | no |
| Pushes, PR lines and files changed, commits | webhook | M | per push / open / merge | raw 400 d | no |
| Test runs: count, failures before success, minutes, cancelled | `workflow_run` / check runs | M | per run | raw 400 d | no |
| Review rounds per PR and per task | reviews, `pr_phase` | M | per review | raw 400 d | no |
| Review findings and severity | review report | A | per review | raw 400 d | no |
| Reviews later wrong: approved, then reverted, broke main or got a "Caused by" bug | joins | M | rolled up | 400 d | no |
| Files changed outside the task's Paths (scope creep) | router file cache | M | at open and merge | 400 d | no |
| Reverted or reopened later | revert line, `pr_reopened` | M | on the event | raw 400 d | no |
| Escaped defects ("Caused by: #N") | issue text line, number only | M | issue opened/edited | raw 400 d | no |
| Planner: tasks written, needed a question, closed without a PR, duplicates | issue events, labels | M | on the event | raw 400 d | no |
| Holds of every kind, with time of day | dispatcher, router | M | once per hold | raw 400 d | no |
| Estimate at hand-out vs actual (usage and time) | `claim_granted` + rollups | M | hand-out, run end | 400 d | no |
| Daily sums per repository, agent, role, tier, model | rollups | M | every 15 min | 400 days | no |

## 2. Measure: usage reports

### The report

One JSON shape, whatever the agent. Every field but `repo`, `report_id` and one token count is optional.

```json
{
  "repo": "owner/name",
  "report_id": "0b9c…",            // idempotency key (random, per report)
  "start_id": "s-7f3c",            // the start this run came from: ties the report to a run
  "agent": "builder-a",            // the agent's name (normalised, below)
  "run": "a1f3…",                  // the agent's own session or thread ID; stored hashed
  "role": "builder",               // builder | reviewer | planner | other
  "task": "#12", "pr": 41,
  "kind": "final",                 // final | snapshot (totals so far in this run)
  "started_at": "…", "ended_at": "…",
  "end": "done",                   // done | no_work | run_limit | plan_limit | code_host_limit (amended 2026-11-06, launch "From 1 agent to 1,000 or more") | budget | error | other
  "resets_at": "…",                // only with "end": "code_host_limit": when the code host's limit resets
  "tokens": {"read": 21000, "written": 9000, "cache_read": 1800000, "cache_write": 140000, "reasoning": 0},
  "models": [{"model": "claude-opus-5", "read": 21000, "written": 9000, "cache_read": 1800000, "cache_write": 140000}],
  "cost": {"micros": 4120000, "currency": "USD", "estimate": true},
  "plan": [{"window": "five_hour", "used_percent": 23.5, "resets_at": "…"}],
  "steps": 84,
  "review": {"findings": {"high": 0, "medium": 2, "low": 1}},
  "source": "claude-code-hook"
}
```

- `read` is fresh input, without cache. Adapters map their vendor's fields so the four kinds never overlap (Codex: `read = input_tokens − cached_input_tokens` [check]). `reasoning` is kept apart and weighted per source (below).
- **Snapshots are totals so far**, so a lost or repeated snapshot changes nothing: Mergepace keeps the largest per run, and a `final` closes the run.
- `source` and plan window names are free strings in the core (1 to 40 characters from `[a-z0-9_.-]`); only reporters know vendor names. `resets_at` is an RFC 3339 time (reporters convert vendor forms, such as the status line's epoch seconds) and is **clamped to now + the window's length** (`five_hour`: 5 h; any other name: at most 7 days). The top-level `resets_at` goes only with `code_host_limit` and is clamped to now + 1 day; without it, starts wait 1 hour.
- Limits: each count 0 to 10¹⁰; `model` up to 100 characters from `[A-Za-z0-9._:/@-]`; `models` up to 8; `plan` up to 4; no other text is accepted. Unknown fields are refused with a sentence naming them.

### Who may report what

- **The start ID is the identity.** A report with a `start_id` is accepted only if that start exists **in the same repository** and is in flight or ended less than 6 hours ago. Over MCP, the caller's login must be the login that called in on that start. Over the API, the access key must be for that repository and, when the start's call-ins came through MCP, made by that same login (the key's `By`); the server token may report for any start of a repository it serves.
- **One form for agent names.** Usage rows keep the stable name (#68: start ID removed, trimmed, lower case) and the login apart. MCP records `login/name` today; it is split into the two. The hook sends the bare name. Matching a report to a run never uses names, only start IDs.
- **Reports without a start ID** (polling agents, people, `mergepace usage` by hand) count in their own repository's numbers and repository budgets only, **never in organization or project budgets**, and never cover another run's reservation or assumed usage. They aren't matched to any start by time: other open starts keep their reservations, so the repository may count that work twice, which only makes it stricter.
- **A cap per run on shared budgets.** One run adds to organization and project budgets at most its per-run usage limit (below). The rest counts only in its repository, and an alert says: "A report for run [s-91d2] says [9.4M] tokens, over its limit of [1M]: counted as [1M] in shared budgets." People with write access see **"Ignore this report"**: it takes the report out of every number and budget (the run then counts as assumed) and goes in the audit log.
- **Plan holds stay in the reporting repository**, unless an admin of a level turns on "A plan limit reported in one repository holds all of [level]" (off by default). Where such a hold reaches repositories other than the one that reported it, they show "A plan limit was reported in [level]. Starts again at 14:20.", never which repository or how much.

### Ways in

1. **`POST /api/v1/usage`**, with an agent access key (`mpt_…`) for that repository or the server token. Answers `202` once the report is saved, `200` for a repeated `report_id`. Without a database: `503` "Usage needs a database. Whoever runs this server sets DATABASE_URL." Limit: 600 reports an hour per repository (`429` with `Retry-After`).
2. **MCP tool `report_usage`**, same fields and checks. It needs no network change in cloud sessions (connector traffic bypasses the allowlist).
3. **Reporters**, small adapters that build the report from the agent's own logs on its machine:
   - **Claude Code hook** (`docs/agents/claude-code/mergepace-usage.sh`, copied into the user's repository as `.claude/hooks/mergepace-usage.sh`, with a `.claude/settings.json` snippet).
     - **When:** `Stop` fires at the end of every turn [check], so it sends a **snapshot**; `SessionEnd` (any reason, `resume` and `clear` included) sends the **final** report; `PreToolUse` on every Mergepace tool (`next_task`, `claim_task`, `renew_claim`, `release_claim`, `can_merge`, `approve_pr`) sends a snapshot **before each call**, which is required once a usage budget is set (see "How far over a budget can go") [check the matcher for connector tool names, seen as `mcp__Mergepace__next_task`, and that a `PreToolUse` hook can finish its POST before the call goes out].
     - **What it reads:** `transcript_path`, plus the subagents' transcripts, which are separate files (`agent_transcript_path` on `SubagentStop`) [check where they sit]. It keeps only `message.id`, `message.model`, `message.usage` and timestamps, deduplicates by `message.id`, sums, and counts tool calls. It never reads or sends message text.
     - **Needs** `sh`, `jq` and `curl` [check they're in the cloud image]. If anything is missing or fails, it exits 0 and prints one line to stderr, so it never blocks the agent.
     - **Start ID and name:** the prompt templates (#67) tell the agent to write its start ID and name to `.git/mergepace-agent` (never committed) as soon as it knows them. Without that file, the report has no start ID (see above).
     - **Sending, option A (direct):** the cloud environment's network access is Custom with the Mergepace host added, and the access key is a network secret for that host, so the session never sees it. Locally: `MERGEPACE_URL` and `MERGEPACE_TOKEN` in the environment.
     - **Sending, option B (no network change):** nothing can be asked of the agent at `SessionEnd`, so option B sends at `Stop`: if it can't reach Mergepace, the hook blocks the stop once (`stop_hook_active` prevents a loop) with a reason asking the agent to call `report_usage` with the exact JSON it prints. That costs one short extra turn. [check] that a `Stop` block works in scheduled cloud runs.
   - **`mergepace work`** (UI work item 7) runs the agent command itself, so it reports exactly, per task, with its start ID: for `claude -p --output-format json` from the result's usage and `total_cost_usd`; for `codex exec --json` by summing `turn.completed.usage`; for any other command, nothing (not known). It passes `--max-budget-usd` when a per-run cost limit is set.
   - **Codex outside the worker:** a tiny filter, `mergepace usage codex --start s-7f3c < events.jsonl`, sends the sums.
   - **Anything else:** no reporter; its runs are "not known". A person can still send reports through the API.

### Not known is never zero

- A run with no report is `not_known`. Its usage is never added as 0 anywhere.
- Every usage sum shows how much it covers: "about 4.5M tokens from 52 of 60 runs; 8 runs not known".
- Averages use only reported runs. Estimates also leave out every task that had any run not known (its total would be too low).
- **Budgets count an unreported run as assumed usage** (see "What counts in a window"). A later report with its start ID replaces it in the same transaction.

### Usage as one number

Budgets and comparisons need one number. **Usage = read × 1 + saved to cache × 1.25 + re-read × 0.1 + written × 5 + reasoning × r**, the ratios of Anthropic's list prices [check]. The weights are set per server **per source** (`usage.weights.<source>` in `.mergepace.yml`, plus a default row), because vendors count differently: `r` is 0 where reasoning is already inside "written" (Codex [check]) and 5 otherwise. Raw counts are always kept and downloadable, so weights can change and rollups be recomputed. See the questions.

### Tying usage to tasks, pull requests and reviews

A run can take up to 3 tasks (launch design's loop) or review several pull requests. Rules, in order:
1. A report or snapshot that names a `task` or `pr` goes there.
2. **Snapshots at task boundaries:** the usage between two snapshots goes to the task the agent held in between (from claim events); the snapshots before each Mergepace call give these boundaries.
3. Otherwise a builder run's usage is split across its tasks by the time each was held; a reviewer run's equally across the pull requests it asked `can_merge` about, approved or reviewed in the run. A run that touched none is "did nothing".
4. A pull request's usage = its task's builder usage (every round, fixes after changes asked included) + review usage tied to it + merger runs tied to it. Review rounds = changes-asked parts + 1.

## 3. Evaluate

Computed by the stats worker (same timer, locks and refresh rules as the stats design), summed per repository, project and all, over the repositories a person can see (and, for usage and cost, only where they may see usage: see "Who sees usage").

**Numbers**, each with "from N of M runs":
- Usage in all; per day; by role (building, fixing after review, reviewing, merging, planning, runs that did nothing); by tier; by model as given; by agent.
- **Usage per merged pull request**: usage of merged pull requests (as above) plus their share of planning, divided by merged. Also the median.
- **Usage on work thrown away**: tasks given back or run out without a pull request; pull requests closed without merging; the first attempt of a redone task; duplicate work (two pull requests for one task, as in #52); runs that did nothing. (Test runs stopped by a newer push are time, not usage, and stay in the stats design.)
- **Per run**: setup minutes (start to first call), working, waiting for tests, test runs and failures before success, steps, why it ended.
- **Per task**: estimate vs actual (usage and time), files changed outside Paths, review rounds, reverted or reopened later, bugs that point back.
- **Per review**: findings by severity (when reported); reviews later wrong (approved, then reverted, broke main or got a "Caused by" bug within 30 days).
- **Planner**: tasks written, needed a question, closed without a pull request, closed as duplicates; planner usage per task written.
- **Limits hit**: 429s, plan limits reported, holds of each kind, by hour of day (UTC), so peak hours show.
- **Tier comparison**: per tier, tasks taken, merged share, review rounds on average, usage per merged pull request, usual time to merge, reviews later wrong. The point: does light do well enough?

### Suggestion rules (added to the stats design's table)

Common rules from the stats design apply (window, enough data, one link, never looser rules). **Order:** alerts come first, with the problems; rules 13 to 16 have no time involved, so they come after the rules with time, by the usage involved, most first. (On the Org mockup, the usage suggestion is fourth, so it isn't in the top 3; it shows on the repository's Report.)

| # | id | Shown when | Sentence | Link |
| --- | --- | --- | --- | --- |
| 13 | `usage_reviews` | 5 or more reviewed pull requests, reported usage covers 70% of runs, and reviews are 40% or more of usage | Many rounds (average 2 or more): "Reviews used [42%] of usage, mostly on pull requests reviewed [3] times or more: add what the reviewer usually asks for to what agents are told with each task." Otherwise: "Reviews used [42%] of usage, about [300k] tokens each: tell the reviewer to read only the changed files and their tests." | Rules › What agents are told (`#instructions`) / Agents › Write the two tasks (`#two-tasks`) |
| 14 | `tier_mismatch` | 5 or more tasks of one tier ran on a stronger launcher because none of their tier worked | "[12] light tasks ran on the strong launcher (no light launcher works). Light tasks here use about [60k] tokens each on it: add a light launcher." Never the other way: a risky task never gets a weaker launcher (#82). | Agents › Let Mergepace start it (`#start-builder`) |
| 15 | `usage_thrown` | 20% or more of reported usage, and at least 500k, went on work thrown away | Mostly given back: "[28%] of usage went on tasks given back or run out ([5] tasks, about [1.2M]): make tasks smaller and clearer." Mostly closed: "[28%] of usage went on pull requests closed without merging: check tasks aren't done twice." Mostly idle: "[28%] of usage went on runs that did nothing: let Mergepace start agents only when there's work." | Report › Wasted work (`#waste`) |
| 16 | `budget_held` | 5 or more holds by a usage budget (`start_held` with `usage_budget` or `usage_pace`, plus `task_asked` answers with those codes from `next_task`, `claim_task` or a reviewer's `can_merge`) while tasks or reviews waited | "Mergepace held [9] starts because the [5-hour] budget was used up, while [6] tasks waited: raise that budget, or spread it over the window." (Text only; budgets are the owner's money.) | Agents › Budget (`#budget`) |

### Alerts

Alerts are problems shown first in "What to change" on the Report and Your repositories (kind "Alert", red), and readable at `GET /api/v1/alerts?repo=` (read access, same visibility as usage) so an existing daily summary can include them. No email or chat service is added.
- **Usage spike**: a day's usage over twice the median of the last 14 days, with at least 7 days of reports.
- **Runaway run**: a run over its per-run limit, or over 3 times the high end of its reservation, or over 3 hours; also a report over the per-run cap on shared budgets (with "Ignore this report").
- **Same failure twice**: the same test workflow failed on two commits in a row of one pull request, or the same task was given back twice.
- **Too many review rounds**: a task reached the review-round limit (below).

Each alert goes away when its cause ends (24 hours after, for one-off events).

## 4. Estimate

### What is estimated

- **A builder task**: its whole builder usage, every round included; and its time from taken to merged.
- **A fix round** after changes were asked, by the pull request's size.
- **A review** of one pull request at one head.
- **A merger run**, and the **setup** of a run (from its start to its first claim or review).

### How (plain arithmetic)

Each finished unit is a sample with its features: repository, role, tier, **area** (the first path segment shared by all of the task's Paths, or "several"), **size** (Paths entries: 1, 2 to 3, 4 or more; for reviews and fixes, the pull request's changed lines: up to 50, 300, 1,000, more). Samples from the last 90 days count, and only units whose runs all reported (a task with any run not known is left out).

The estimate comes from the first group, from the most similar down, with 5 samples or more:
1. same repository, role, tier, area and size;
2. same repository, role, tier and area;
3. same repository, role and tier;
4. same project, role and tier;
5. same organization, role and tier;
6. a fixed default per role and tier (builder: light 60k, standard 200k, strong 500k; fix round 80k; review 80k; merger 20k; setup 20k; see the questions).

From the group: the median (shown as "about"), the 20th and 80th percentiles (the range; the 80th is the **high end** used for reservations), and the number of samples. **Confidence**: "good" for groups 1 or 2 with 20 samples or more and a range no wider than 3 times; "fair" for 5 or more samples; "a guess" for the default, whose high end is twice the default. Percentiles are exact over at most the newest 500 samples per group, so the work stays bounded.

Shown on tasks: "about 120k tokens (usually 80k to 200k, from 14 similar tasks)"; with a guess: "about 200k tokens (a guess: no history yet)".

> **Amended 2026-12-22** (owner): on a page, a task's estimate is only its usual range, each end rounded to two significant digits: "usually 270k to 900k tokens", not "about 463k tokens (usually 268k to 903k, from 411 similar tasks)". Tasks of one size share one estimate, so the middle value and the sample count read as more exact than they are. A guess reads as before. The API's and the agents' answers (`sentence` and the numbers), the size limits, reservations and "Big task: about 900k tokens. Split it." don't change.

### Learning and accuracy

- `usage_estimates` is recomputed by the stats worker for a repository when it refreshes (every 15 minutes while active).
- The estimate shown when a task is handed out is kept on its `claim_granted` (median and range). When the task's pull request merges or the task ends, actual vs estimate is stored. The Report shows "Estimates were in range for [11 of 14] tasks; actual usage was [1.3] times the estimate on average", per tier.

### Forecast

For each budget with a window: the average usage per hour over the last 24 hours (weekly and daily windows) or the last hour (windows of 5 hours or less), plus what's reserved, projected to the reset. Shown only if it runs out before the reset: "At this pace this week's budget runs out Sun 18:00 (it resets Mon 09:00)."

## 5. Limits

All limits are owner-set, with safe defaults, settable at every level (server, organization, project, repository, as docs/design/projects/README.md), and changed only by people (never by an agent key). Limits only ever stop or slow work. They never loosen merge rules, never move a task to a weaker tier, never skip tests or reviews, and never merge anything.

### Usage budgets

A budget is: an amount of usage, a **window**, and optionally a **tier** (a budget for strong work only).
- Windows: `rolling` (the last N hours, 1 to 168; "every 5 hours" is a rolling 5) or `fixed` (resets each day at a time, or each week on a day and time, UTC).
- Up to 4 budgets per level (for example: 1.5M every 5 hours, 5M each week, 2M of strong work each week).
- **A tier budget counts the tier of the agent doing the work**: the launcher's tier for runs Mergepace started (#82 may run a light task on a stronger launcher, and that usage is strong usage), the task's tier for agents that poll.
- **Budgets add up, they don't replace each other.** Unlike other settings (nearest level wins), a budget at an organization or a project caps the **sum** of the usage of every repository under it, and a repository's own budgets are on top. Work must fit every budget in its chain. Lock: "only stricter" means lower levels may add budgets but not remove the ones above; `locked` means lower levels may not add their own.
- Default: no budget (measuring is on, holding is off). Setup suggests one once reports arrive: "Set a 5-hour and a weekly budget so agents don't use up your plan."
- A **reserve** (default 15% of each budget) can only be used to finish work in flight: the fixer for a broken main, reviews, merges and requested changes. New work can't eat it.
- **Spread over the window** (default on for windows over 24 hours, off otherwise): new work may use at most `amount × (time passed in the window ÷ window length) + 20% of amount`, so a weekly budget isn't spent on Monday. For rolling windows, spreading is off.
- **Plan limit seen**: when a report with a start ID says a plan window is at 95% or more (setting), starts and hand-outs in that repository hold until that window's (clamped) `resets_at`; at every level that turned on "holds all of [level]", for that level too. A launcher fire refused for a usage limit counts the same [check the answer].
- **When any usage budget is set, a per-run usage limit is required** for every role (below); it can be raised but not turned off.

### Reservations: counted per hand-out, not per start

Work is counted **before** it uses anything, by reserving its estimate's high end. Every reservation belongs to a **run** (its start ID) and, for tasks, to a **claim**.

| Event | Reserves |
| --- | --- |
| A builder start for new work (dispatcher) | the setup estimate + the high end of the **smallest ready task** (the least it will take, if it takes one) |
| A start for a fixer, a merger or requested changes | the setup estimate + the fixer task's, merger's or fix round's estimate |
| **Every hand-out** of a task (`next_task` or `claim_task`, a run's 2nd and 3rd task included) | the task's estimate (a fix round for requested changes), less what the run's start already reserved for it |
| A reviewer start | one review estimate **per pull request waiting**, up to "most reviews per run" (default 5) |
| **A review hand-out**: a reviewer run's `can_merge` on a head that needs a reviewer agent's approval | one review estimate, unless the run's start already reserved one for that pull request |

**Every hand-out checks every budget**, not only the first one of a run: a run that took one task may be told `wait` for its second, and a reviewer's `can_merge` may answer `wait` (`quiet_hours`, `plan_limit`, `usage_budget`) before it reviews. A run counts as a reviewer when its launcher's role is reviewer, or, for agents that poll, when it has never taken a task.

**Snapshots are set against reservations** in the report's own transaction: the new usage since the run's previous snapshot fills the run's open reservations oldest first, each up to its high end; whatever is left over counts as usage above reservation. A reservation's open amount is `max(0, high end − usage set against it)`.

### When reservations end

A reservation counts only while its run or claim is in flight. It ends at the first of:
1. **The fire is refused**: when the launcher answers that it didn't start the run (`limited` after a 429, a plan or usage limit, or `failed`), the start's reservations are released in the same transaction that records that answer (launch design, #42's `Result`). A `pending` answer (timed out, may have started) keeps them until rule 3 or 4.
2. **The run's `final` report**: every open reservation of that run is released in the report's own transaction; from then on only reported usage counts.
3. **The run's assumed row**: when a run ends with no `final` (30 minutes after its last claim ended with no call since, or 3 hours after its last call; **a run that never called in has its start time as its "last call"**), the stats worker writes one assumed row per (repository, start ID), under its per-repository lock, with `ON CONFLICT DO NOTHING`, and releases the run's open reservations **in the same transaction**. The assumed amount is **the sum of the high ends of every reservation the run made, minus what the run already reported** (at least 0), so snapshots aren't counted twice. A later report with that start ID deletes the assumed row in its own transaction.
4. **Backstop**: once a reservation's claim has ended (below) and its run made no call for 3 hours, the stats worker releases it through rule 3, so nothing stays reserved for ever. **A start that never calls in** is released through rule 3 as soon as the launch design marks it as not working (no call-in within 10 minutes), without waiting 3 hours; its assumed amount is its setup reservation (it can't have taken a task).
5. **Claims without a start ID** (agents that poll): the reservation ends with its claim. Their reports count only in their repository; nothing is assumed for them.

Claims end where the code ends them today: `claim_done` when the task's pull request merges into the default branch or its issue is closed as completed (`internal/web/webhook.go`), `claim_released` on `release_claim` or an issue closed as not planned, `claim_expired` when nobody renews it, and a takeover. **Opening a pull request doesn't end a claim and doesn't release anything**: the run may still fix it after a review. **A takeover moves the old claim's open reservation to the new claim** (same task), so the work isn't counted twice or dropped.

### What counts in a window

For each budget: `counted = reported usage in the window + assumed usage in the window + open reservations`.
- Reported usage counts at the time of its report (each snapshot adds only what is new since the run's previous one).
- The amount counted per run in shared budgets is capped as in "Who may report what".

### Checking a budget: atomic, never from a cache

The decision is made **in the same database transaction that records the start or the hand-out**:
1. Take `pg_advisory_xact_lock` for each level in the work's chain that has a usage budget, always in the same order (server, organization, project, repository), so two server copies can't deadlock or both pass.
2. Read the level's window sum (buckets), assumed rows and open reservations, fresh.
3. If the estimate fits every matching budget (minus the reserve for new work, and under the spread line for new work), insert the reservation rows and the start or claim; otherwise roll back, and record the hold.

The same per-level locks are taken by every other write that changes a level's sum: reports and assumed rows (their bucket rows), rebuilding a level's buckets when its first budget is set, and moving a repository between projects.

The dispatcher's `Decide` stays pure and uses the same numbers (read fresh for the decision) to choose what to try, but the transaction is what allows it; a start Decide asked for that doesn't fit at write time isn't sent. Pages may show sums cached for a minute; decisions never use them.

**Claims under a budget write through.** For repositories with a usage budget, a claim is written to the `leases` table row by row in the reserving transaction (a new per-row insert, update and delete path; today's `SaveLeases` deletes and rewrites every claim, `internal/store/store.go`). The in-memory `Grant` (or `TakeOver`) is applied only after that transaction commits, and undone if the commit fails, so memory and database never disagree about a reserved claim.

### How far over a budget can go

Mergepace never starts or hands out work whose reservation doesn't fit. A window can still end over its budget, because runs may use more than they reserved, and Mergepace can't stop a run from outside: it can only refuse the next hand-out and tell the run to stop at its next call.

**When any usage budget is set, each run should report a snapshot before every call it makes to Mergepace**: the Claude Code hook's `PreToolUse` on the Mergepace tools (option A, direct sending), or `mergepace work`, which reports before it calls. Then the bound, per window, is:

`budget + Σ over runs in flight of (their per-run usage limit − what they reserved) + what each uses between its last call to Mergepace and stopping + usage reported by runs without a start ID`

With the default per-run limit (twice what the run reserved), a run can go at most its reservation over before its next call stops it. **Runs whose reporter doesn't snapshot before each call** (option B, Codex outside the worker, agents that don't report) can't be stopped by usage: they are bounded only by "most minutes per run" and the claim length, and the Agents Budget block says so next to their launcher: "This agent doesn't report before each call, so its runs can only be stopped by time." The success measure checks this bound, not "never over".

### Per run

- **Most minutes per run**, default 180 (today's loop rule, now a setting), for builders and reviewers.
- **Most usage per run**, per role: off when no usage budget is set and fewer than 10 runs of that role and tier reported; then 5 times their median; **required when any budget is set**, defaulting to twice what the run reserved.
- **Most reviews per run** (reviewers), default 5. After that many, `can_merge` and `approve_pr` answer `run_limit`. Reviews beyond those the start reserved are review hand-outs (above); the per-run usage limit covers the rest.
- A run is checked at every call it makes to Mergepace (`next_task`, `claim_task`, `renew_claim`, `can_merge`, `approve_pr`, `report_usage`) against its snapshots and minutes. When over: it is told to stop (answers below) and recorded as `task_held run_limit` on the task it holds.
- **Runs without a start ID** (agents that poll): minutes count from each claim (the claim length already bounds them), and their usage limit can't be checked live; their hand-outs still reserve against repository budgets.

### Per task

- **Most review rounds**, default 3. After the third "changes asked" on a task's pull requests, the task is **set aside**: the dispatcher's "requested changes" rule doesn't start a builder for it, `next_task` doesn't hand it out (`task_held review_rounds`), and the Overview shows it with "Needs a person or a split: 3 review rounds". **Only a person** with write access, signed in on the web, can reset the count with "Hand it out again" (no key or agent can, and editing the task's text doesn't). With the optional Issues: write permission and labels opted in, Mergepace adds the label `agent-needs-person`; otherwise nothing is written to the code host.
- **Biggest task**, default off. When set (in usage), a task whose estimate's median is above it shows "Big task: about [900k] tokens. Split it." on the Overview and in the task list (`GET /api/v1/tasks?repo=&too_big=1`, U10), so a planner can split it. "Also hold big tasks" (off by default) makes `next_task` skip it (`task_held too_big`).

### Quiet hours

Hours (UTC, per weekday) when Mergepace starts no agent and hands out no task, for example to keep the plan for the owner's own daytime work. Runs already going finish the task they hold. Default: none.

### Existing limits stay

Agents at the same time, the daily start budget, one builder per merge (or one a minute up to the target while enough tasks are free, see the launch design's dispatcher step 7), open pull requests, and "main is broken: only a fixer" all stay as they are and apply first.

### The dispatcher (amends docs/design/launch/README.md)

`dispatch.Facts` gains, gathered fresh by the caller (Decide stays pure):

```go
type UsageFacts struct {
	QuietUntil    time.Time      // zero when starts are allowed now
	PlanHeldUntil time.Time      // a reported plan window at its limit
	Budgets       []BudgetState  // every budget in the repository's chain
	Estimate      map[Rule]int64 // the high end each rule's next start would reserve (reviewer: per waiting PR, up to the cap)
}

type BudgetState struct {
	Level, Name string
	Tier        string // "" = all work
	Amount      int64
	Counted     int64 // reported + assumed + open reservations
	PaceRoom    int64 // room left under the spread line; -1 when not spreading
	Reserve     int64
	FreesAt     time.Time // when enough leaves a rolling window, or the fixed reset
	Visible     bool      // the people this sentence is for may see the amounts
}
```

Order of checks, after today's stop conditions:
1. Quiet hours → hold all (`quiet_hours`).
2. Plan limit seen → hold all (`plan_limit`).
3. For each start the rules would make, in today's order (fixer, reviewer, merger, requested changes, new work), its reservation must fit **every** matching budget: `Counted + estimate ≤ Amount` (minus `Reserve` for new work), and for new work also `estimate ≤ PaceRoom`. If not, it is held (`usage_budget` or `usage_pace`).
4. Each start made adds its reservation to `Counted` for the next rule in the same decision. The runner then records each start in the reserving transaction above.

The runner wakes the dispatcher at the earliest `FreesAt`, `QuietUntil` or `PlanHeldUntil`, besides its one-minute tick, so work resumes when the window frees up. Every hold is recorded once as `start_held` with its code (stats design). `Start(...)` passes the tier (#82) and the estimate; the start text may say "This task is estimated at about 120k tokens", as a hint only.

**When a budget is tight** (any matching budget under 25% left), `next_task` hands out, among ready tasks of the same priority, those that fit first, smallest estimate first, **except tasks ready for 24 hours or more, which keep their normal order** so big tasks aren't starved. It never changes a task's tier and never skips priority order across priorities. A task that doesn't fit while a smaller one does is recorded as `task_held budget`.

**Off-peak and before a reset**: quiet hours cover "run at night". "Use what's left before the reset" (off by default): in the last hour of a fixed window, spreading is ignored for new work, so unused budget isn't lost; budgets and every other limit still apply.

### What agents are told

**No new `route.Result` status.** Holds use today's `wait` with #62's `Why` code; agents already stop on `wait`. New codes, with their sentences:

| `Why` | Sentence (repository budget, amounts visible) | Sentence (a shared budget above the repository) |
| --- | --- | --- |
| `usage_budget` | "This repository's usage budget (every 5 hours) has about 180k left; the next task needs about 300k. Stop now; work starts again about 14:20." | "A shared usage budget of organization [mergepace] is nearly used. Stop now; work starts again about 14:20." |
| `usage_pace` | "The weekly budget is being spread over the week. Stop now; the next task can start about 15:40." | same, without amounts |
| `quiet_hours` | "No new work until 22:00 UTC (quiet hours). Stop now." | (same) |
| `plan_limit` | "Your agents' plan reported its 5-hour limit nearly used. Stop now; work starts again at 14:20." | (same) |
| `run_limit` | "This run reached its limit (180 min / about 1M tokens). Push nothing half-done, give the task back with release_claim, and stop." | (same) |

- `next_task` and `claim_task` answer `wait` with these codes.
- `renew_claim` gains `renewed`, `why` and `reason`: with `run_limit` it answers `renewed: false` and the sentence, and the claim ends at its time. Other holds don't affect a claim already held.
- Reviewers: `can_merge` answers gain `why` (`run_limit` after "most reviews per run" or the run's limits; `quiet_hours`, `plan_limit`, `usage_budget` when a review hand-out doesn't fit) with "This run reached its limit: finish the review you're on, then stop." or the hold's sentence; `approve_pr` answers gain `why: run_limit`.
- Task-level reasons (`review_rounds`, `too_big`, `budget`) never reach the agent as a stop: `next_task` just hands out another task or answers `no_free_task`.
- Every `wait` with one of these codes is recorded as a `task_asked` event with the code in its Detail (the stats design's `why` code), whether it came from `next_task`, `claim_task` or a reviewer's `can_merge` (Detail also names which: `via next_task`, `via claim_task`, `via can_merge`), so holds of polling agents and reviewers count like the dispatcher's `start_held`.

**Amendments to open issues** (the planner edits their "Done when" lists; if one has merged, U14 does the change):
- **#62** (`next_task` reasons): `Why` gains `usage_budget`, `usage_pace`, `quiet_hours`, `plan_limit`, `run_limit` with the sentences above; `docs/connector.md` lists them under "stop when you get one"; tests: each code from `Next` and `Claim`, shared-budget sentences carry no amounts, main red still wins.
- **#67** (prompt texts): both texts: write the start ID and agent name to `.git/mergepace-agent` when known; stop on any `wait` code (the three of #62 plus the five above); "stop after 3 tasks or 3 hours" becomes "stop after 3 tasks, or when Mergepace answers `run_limit` (this repository's most minutes per run)", with the number filled in from the repository's setting; on `run_limit`, push nothing half-done, `release_claim`, stop; reviewer: review at most "most reviews per run" pull requests, and stop when `can_merge` or `approve_pr` answers `run_limit` or `wait`; usage reporting is set up by the hook, not by the agent (except option B). Tests: both texts name every code, the file rule, the filled-in minutes and the reviews cap; `docs/prompts.md` matches.

## Who sees usage

- **Shared budgets** (organization and project): amounts, percentages and forecasts are shown only to people who can see every repository at that level, or are its admins. Everyone else sees "Held by a shared budget of organization [mergepace]; starts again about 14:20" and no numbers. Agent sentences never carry amounts for levels above the repository.
- **Public repositories:** usage and cost (the Report's Usage section, the Agents table's Usage column, usage files in the export, alerts about usage) are shown only to people with write access; others see "Usage is shown to people with write access." Private repositories: anyone who can see the repository (as the stats design).
- The Org page sums only what the person may see, as today.

## Screens

The UI rules apply: plain words, one main button, problems first, tables scroll on phones.

- **Report** (Report.dc.html, amended): "Download everything" next to the report download; usage suggestions and alerts in "What to change"; a "Usage" line in Wasted work; a new **Usage** section (`#usage`) after Wasted work: the explanation line, four numbers (usage in all, per merged pull request, on work thrown away, runs not known), the budget lines with their forecast, "By kind of work", the **tier comparison** table, estimate accuracy, limits reached by hour; the Agents table gains "Usage" (total and per merged). New states: `no_usage_reports` (steps to set up a reporter), `budget_held`.
- **Your repositories** (Org.dc.html, amended): a fifth total "Usage, last 7 days" with the tightest budget's state and forecast; a status banner while starts are held by a budget; each project group's summary gains its usage; the table gains "Usage per merged". New state: `budget_held`.
- **Overview** (Main.dc.html, amended): each "Up next" task shows its estimate ("usually 80k to 200k tokens", amended 2026-12-22); a big task shows "Big task: about 900k tokens. Split it."; a set-aside task shows "Needs a person or a split" with "Hand it out again" (write access, web sign-in only).

**Boards still to draw** (by the planning session, before U16; described here so they can be drawn):
- **Setup › "Agents report their usage"** (`#usage-report`). Done when 90% of the last 20 runs started by Mergepace reported, and, once a usage budget is set, sent a snapshot before each Mergepace call. Otherwise a problem card: "Mergepace doesn't know how much [8 of 20] runs used. Set up the usage report for each agent." Then one tab per platform with numbered steps (Claude Code option A: add the host to the environment's allowed domains, add the access key as a network secret for it, copy the hook and the settings snippet; option B: copy the hook only; `mergepace work`; Codex filter; "Other agents: send usage with `POST /api/v1/usage` or the `report_usage` tool (see the usage docs)" (amended 2026-11-21, #3014)). A "Test" button shows the last report: "Last report: 4 min ago from builder-a, run s-7f3c, about 180k tokens."
- **Agents › Budget** (`#budget`), after the launchers. Each launcher row gains its tier and "Reports usage: yes, last report 10 min ago" or "Not known: set up the usage report" (link to Setup). The block, for the repository:
  1. One line per budget in force, with its level and tier: "Each week, organization mergepace: about 4.1M of 5M used (82%) · runs out Sun 18:00 at this pace". A bar plus the numbers as text. Without visibility: "Organization mergepace has a weekly budget (amounts shown to its admins)."
  2. "Set aside for work in progress: about 600k (2 tasks, 1 review)."
  3. State, one of: "Starting normally" / "Holding: the 5-hour budget is used up. Starts again about 14:20." / "Spreading: next start about 15:40." / "Quiet hours until 22:00 UTC." / in the repository that reported it: "Your agents' plan reported 96% of its 5-hour limit used. Starts again at 14:20." / in a repository reached through "holds all of [level]": "A plan limit was reported in [organization mergepace]. Starts again at 14:20." (no repository, no percentage).
  4. Today's start budget (as the launch design) and per-run limits ("Each run: at most 180 min, about 1M tokens, 5 reviews"). Next to a launcher whose runs don't report before each call: "This agent doesn't report before each call, so its runs can only be stopped by time."
  5. "Change budgets" opens the settings level where they're set ("from organization mergepace").
- **Settings at each level** (Levels.dc.html): sections "Usage budgets" (list of up to 4: amount, window, tier; reserve; spread), "Each run" (minutes, usage, reviews), "Review rounds", "Quiet hours" (a weekday × hour grid with a text list for screen readers), "Biggest task" (amount; "Also hold big tasks"), "Plan limits" (percent; "holds all of [level]"), "Use what's left before the reset". Each with the projects design's lock question; budgets' lock reads "Can projects and repositories in mergepace add their own budgets?".

## Data

### Tables

One migration (next free number when written), new indexes built as the stats design says.

| Table | Key | Holds | Kept |
| --- | --- | --- | --- |
| `usage_reports` | id; unique (repo, report_id) | received at, repo, start ID, agent (stable name), login, run (SHA-256 of the agent's run ID, 16 bytes), role, task, PR, kind, started/ended, end reason, token counts, models (JSON of numbers), cost micros + currency + estimate flag, plan windows (JSON of numbers), steps, findings, source, ignored (by, at) | 400 days |
| `usage_reservations` | id | repo, start ID (empty for polling agents), claim ID, task or PR, kind (`setup`, `task`, `fix`, `review`, `merger`), tier, the level keys it counts against (org_key, project_key, repo_key, PR #2862), high end, usage set against it, created, released at and why (`final`, `assumed`, `claim_end`, `takeover_moved`) | 400 days |
| `usage_assumed` | unique (repo, start ID) | amount, written at | 400 days |
| `usage_buckets` | level kind, level key, tier, 10-minute bucket | reported usage, assumed usage | 8 days |
| `usage_runs` | repo, run | agent, login, role, tier, launcher, start and end, minutes by part, tokens by kind, usage, cost, status (`reported`, `partial`, `not_known`), assumed usage, end reason, steps, tasks, PRs | 400 days |
| `usage_tasks` | repo, task, round | estimate shown (median, range, confidence, group), actual usage and time, review rounds, files outside Paths, set aside, reverted, bugs that point back | 400 days |
| `usage_daily` | repo, day, agent, role, tier, model | usage and tokens by kind, runs reported, runs not known, assumed, thrown away by kind, holds by code and hour | 400 days |
| `usage_estimates` | repo, role, tier, area, size | samples, p20, p50, p80, updated | rewritten |

`stats_pulls` gains usage, review usage, and review rounds. Budgets and limits are `level_settings` rows (projects design).

**Buckets only where a budget is.** `usage_buckets` rows are written, in the same transaction as a report or an assumed row, only for levels that have a usage budget. When a budget is first set at a level, that level's buckets are rebuilt from its repositories' reports and assumed rows for the longest window (at most 8 days), in the same transaction as the setting. Moving a repository between projects rebuilds that repository's share for the old and new project the same way. Both take the per-level advisory locks above. A budget check reads at most 1,008 buckets (7 days) per budget.

### Retention (proposed)

- Raw events (`events`) from 180 to **400 days**; raw usage reports, reservations, runs and tasks 400 days; daily rollups **400 days** (amended 2026-12-31, owner; was 3 years: they name agents, so they don't outlive the reports they come from); other stats rows as the stats design (90 days).
- Why 400: estimates only use 90 days, but raw rows are the only way to **recompute rollups when a definition or the weights change**, and to **compute a new metric over past work** the day it is added. A year (plus a month) also lets the Report compare the same month last year. Rollups alone can't do either.
- A server setting `retention.raw_days` (90 to 730, default 400).
- Bounded: deletion runs daily in batches of 10,000 rows. Setup warns the server's operator when the events table passes 5 GB.

### Download everything

`GET /api/v1/export?repo=&what=events|usage|runs|tasks|pulls|daily&from=&to=&format=jsonl|csv` with read access to the repository (usage files: as "Who sees usage"):
- streamed and gzipped, paged through by ID so memory stays small;
- **one export at a time per repository**, held by `pg_try_advisory_lock` on (export, repository) for the whole stream, so it holds across server copies; and at most one a minute per person. Otherwise `429` with "An export is already running for this repository. Try again in a minute.";
- the same fields as the tables above, nothing else; CSV has a header row and one column per field (JSON fields flattened).

The Report gets "Download everything (JSON lines or CSV)" next to today's report download, opening a small form: what, period, format.

## Privacy

- Kept: numbers (tokens, minutes, counts, cost estimates, percentages), IDs (task and pull request numbers, start IDs, hashed run IDs), agent names, account logins (as today), model names as given, branch names and file paths (as today).
- Never read or kept: prompts, transcript text, code, diffs, titles, issue or review text. The reporters read the transcript on the agent's machine and keep only the four counts, the model and the message ID; the script's source is short and in this repository so anyone can check it. "Caused by:" and "Reverts" lines are parsed where the task text is already parsed, and only the number is kept.
- The export holds only what the tables hold.
- Access keys used to report can only report for starts of their own repository and do what agent keys do today. A leaked key can send false numbers for that repository's runs, capped in shared budgets per run, flagged by the alert, and removable with "Ignore this report".

## Restart safety and scale

- Reports are written in the request, in one transaction with their buckets (and the removal of an assumed row), before the `202`. They don't go through the in-memory event log, so they are never dropped. Repeats are ignored by `report_id`; snapshots keep the largest totals.
- Reservations are written in the transaction that records the start or the claim, under per-level advisory locks taken in a fixed order, so two server copies can't both pass a budget. They are released in the transaction of the run's final report or its assumed row, or by the stats worker's backstop. Assumed rows are unique per (repository, start ID). Claims under a budget are written through before memory changes. After a restart everything is read back from these tables; nothing about budgets lives only in memory.
- Rollups, estimates and alerts run on the stats worker's timer, with its offsets, its 4-at-once cap and its database lock. Quiet repositories cost nothing.
- Everything is per repository, then summed per level from small tables.

## Agnostic

- The core knows only the report shape and "role, tier, launcher". Vendor field names live in the reporters (a shell script, the worker's parsers), never in `internal/usage`, `internal/stats` or `internal/dispatch`. `source` and plan window names are free strings; weights are set per source.
- A new agent needs only a reporter that sends the report, or nothing (not known).

## Questions

- Question: one usage number with weights per source (read 1, saved to cache 1.25, re-read 0.1, written 5, reasoning 0 or 5), or budgets in raw tokens, or in the agents' cost estimates? Proposed: weighted, set per server per source, because cache re-reads are most tokens in agent runs and cost a tenth; raw counts are always kept so this can change. [check] how Claude plan limits weigh them.
- Question: the fixed default estimates (builder light 60k, standard 200k, strong 500k; fix round and review 80k; merger and setup 20k), with a high end of twice that? Proposed: use them until the first 5 samples, then replace with this server's numbers.
- Question: should budgets apply to polling agents and people's own sessions? Proposed: to every agent that asks Mergepace for work (their hand-outs reserve); people's sessions aren't seen and can't be held, so leave room for them in the budget amount.
- Question: a budget per paying account (the Claude account behind the launchers) instead of per level? Proposed: per level in v1; a level usually matches one account.
- Question: per-run usage limit defaults: twice what the run reserved when a budget is set, else off until 10 runs, then 5 times the median? Proposed: yes; a fixed number would be wrong for every repository but one.
- Question: raw retention 400 days (up from 180)? Proposed: yes, for recomputing rollups and new metrics (above), with `retention.raw_days`; rows are small (about 150 bytes; 10,000 events a day is about 1.5 GB a year with indexes, a rough guess).
- Question: bugs that point back need a "Caused by: #41" line on the bug issue. Proposed: a line like "Paths:" and "After:", parsed by the task source, number only; the bug template in docs says to add it.
- Question: issue text length as a size feature for estimates? Proposed: no; Paths count and pull request lines are enough and keep the router from measuring text.
- Question: review findings by severity come only from reviewers that report them. Proposed: optional `findings` on `report_usage` and on the "Review on <commit>: Request changes (2 high, 1 low)" line; nothing is inferred.
- Question: should hitting the review-round limit write a label on the code host? Proposed: only where labels are opted in (AGENTS.md: read-only by default); the Overview shows it either way.
- Question: should usage and cost on public repositories be hidden from read-only viewers? Proposed: yes, shown to write access only.

## Build order

Backend first, each about half a day, one pull request each. **Recording first** (owner: "collect as much stats as possible"): U1 to U6 and the stats design's steps 3 to 6 come before any rollup or screen.

1. **U1 Usage storage.** `internal/usage`: the report type, `Validate` (incl. clamping `resets_at`), `Weight` per source; migration `usage_reports`, `usage_reservations`, `usage_assumed`, `usage_buckets`; store functions with the idempotent insert; cleanup. (Buckets, reservations and assumed rows are filled from U12 on.) Two reviewers (migration). Paths: `internal/usage/**`, `internal/store/migrations/*_usage.sql`, `internal/store/store.go`, `internal/store/store_test.go`. After: #42 (migration number, starts table).
2. **U2 Ways in.** `POST /api/v1/usage` and MCP `report_usage`: start ID checks (same repository, in flight or ended under 6 hours, same login over MCP, key's repository and `By` over the API), name normalisation, limits, "Ignore this report", `202`/`200`/`503`/`429` sentences, `docs/usage.md`. Two reviewers (a new write endpoint taking access keys). Paths: `internal/web/usage.go`, `internal/web/mcp.go`, `internal/web/api.go`, `docs/usage.md`. After: U1, #59 (call-ins by start ID).
3. **U3 Record more from the code host.** Pull request size on open, push and merge; test runs with conclusion (cancelled too) and minutes, on pull requests and main; issue `closed` with `state_reason`; question-label set and removed; "Reverts …#N" and "Caused by: #N" numbers; files outside Paths at open and merge; tier on `claim_granted` and on starts. Merged with stats step 5 if that step hasn't started. Paths: `internal/web/webhook.go`, `internal/events/events.go`, `internal/web/repo.go`, `internal/route/route.go`. After: stats step 5 if open, #82.
4. **U4 Claude Code reporter.** The hook script (snapshot on `Stop`, final on `SessionEnd`, subagent transcripts), the settings snippet, docs for options A and B; a Go test that runs the script on fixed transcripts (skipped when `jq` is missing) and checks no text is sent. Paths: `docs/agents/claude-code/**`, `docs/usage.md`, `internal/usage/script_test.go`. After: U2, #67 (the `.git/mergepace-agent` rule).
5. **U5 Worker and Codex reporters.** `mergepace work` reports per task with its start ID from `claude -p` JSON and `codex exec --json`; `mergepace usage codex`. Paths: `cmd/mergepace/**`, `internal/usage/parse*.go`. After: U2, UI work item 7.
6. **U6 Retention and export.** `retention.raw_days` (events to 400 days), batched deletes, the size warning; `GET /api/v1/export` with its advisory lock; the Report link. Paths: `internal/store/store.go`, `internal/config/**`, `internal/web/export.go`, `internal/web/templates/report.html`. After: U1.
7. **U7 Runs and attribution, pure.** `usage.Attribute(starts, events, reports)` → runs (reported, partial, not known), splits to tasks, pull requests and reviews, inferred end reasons, run parts (setup, working, tests). Fixed fixtures. Paths: `internal/usage/attribute.go`. After: stats step 10.
8. **U8 Usage rollups.** `usage_runs`, `usage_tasks`, `usage_daily`, `stats_pulls` columns; thrown away, tier comparison, planner and limits-hit counts. Two reviewers (migration). Paths: `internal/stats/usage_rollup.go`, `internal/store/**`. After: stats steps 7 and 11, U7.
9. **U9 Estimates, pure.** Features, the six-group ladder, percentiles over the newest 500, samples only from fully reported tasks, confidence, accuracy, forecast. Paths: `internal/usage/estimate.go`, `internal/usage/forecast.go`. After: U8.
10. **U10 Estimates out.** `next_task` carries the estimate; `claim_granted` keeps it; a new read-only `GET /api/v1/tasks?repo=` lists ready tasks with estimates and the `too_big` filter; the Overview's Up next shows them. Paths: `internal/route/**`, `internal/web/api.go`, `internal/web/mcp.go`, `internal/web/templates/main.html`. After: U9, #62.
11. **U11 Limit settings.** Budgets (window, amount, tier, reserve, spread), per-run limits (required with a budget), most reviews per run, review rounds, quiet hours, biggest task, plan-limit percent and "holds all of [level]", "use what's left before the reset", as level settings with their lock kinds and the "budgets add up" rule; rebuilding a level's buckets when its first budget is set. Paths: `internal/settings/**`, the levels package from the projects design. After: projects design steps for storage and resolving, U1.
12. **U12 Budget state and reservations.** Window sums, open reservations, spread line, reserve, `FreesAt`, plan holds, visibility; the reserving transaction with per-level advisory locks in a fixed order; bucket upserts for levels with a budget and the per-run cap on shared budgets, in the report's transaction (with the same locks); snapshots set against the run's reservations oldest first; release on `final`; assumed rows (unique, `ON CONFLICT DO NOTHING`, sum of high ends minus reported) written by the stats worker with the release in one transaction; the 3-hour backstop; takeovers moving a reservation; bucket rebuilds under the locks. Tests with two concurrent writers, a lost final, a late report after an assumed row, a takeover, a fire refused (429, plan limit, error) releasing in the same transaction, and a start that never calls in (released once marked not working, not held for ever). Two reviewers (it decides what may run). Paths: `internal/usage/budget.go`, `internal/usage/reserve.go`, `internal/stats/worker.go`, `internal/web/usage.go`, `internal/dispatch/run.go` (releasing on a refused fire), `internal/store/**`. After: U1, U2, U7, U8, U9, U11, #58, #59.
13. **U13 The dispatcher uses budgets.** `UsageFacts`, the checks and `start_held` codes, reservations per rule (new work: setup + the smallest ready task; reviewer: per waiting PR up to the cap), wake-ups at `FreesAt`, starts recorded in the reserving transaction; tests: never starts what doesn't fit, reserve only for finishing work, tier never lowered, holds resume at reset. Two reviewers. Paths: `internal/dispatch/**`. After: #58, #60, #64, #82, stats step 14, U9, U12.
14. **U14 `next_task`, claims and answers obey limits.** Every hand-out reserves, and a reviewer's `can_merge` on a waiting head is a review hand-out; claims under a budget are written through row by row before the in-memory `Grant`/`TakeOver` (undone if the commit fails); `wait` codes and sentences (no amounts for shared budgets); smallest-fitting-first when tight with the 24-hour age bound; per-run `run_limit` answers on `next_task`, `claim_task`, `renew_claim`, `can_merge` and `approve_pr`; `task_held` with `run_limit`, `review_rounds`, `too_big`, `budget`; review-round set-aside and the person-only "Hand it out again"; the big-task hold; `wait` codes from `next_task`, `claim_task` and a reviewer's `can_merge` recorded in `task_asked`; the #62 and #67 amendments if those have merged. Two reviewers. Paths: `internal/route/**`, `internal/lease/**`, `internal/store/store.go`, `internal/web/api.go`, `internal/web/mcp.go`, `internal/web/merge.go`, `internal/web/approve.go`, `internal/web/repo.go` (the person-only "Hand it out again" handler: web sign-in, same-origin POST, write access), `internal/prompts/**`, `docs/prompts.md`, `docs/connector.md`. After: #62, #67, stats step 6, U10, U11, U12.
15. **U15 Suggestions 13 to 16 and alerts.** Table-driven tests like the stats rules; `GET /api/v1/alerts`. Paths: `internal/stats/suggest.go`, `internal/usage/alerts.go`. After: stats step 13, U8.
16. **U16 Screens.** Report's usage section and states, Your repositories' usage, the Agents Budget block, Setup's row, the Overview's estimates, the level settings, with "Who sees usage". Paths: `internal/web/templates/**`, `internal/web/*.go`. After: the boards listed under "Boards still to draw", stats steps 17 and 18, UI build order 3 to 6, U14, U15.

Tests use fixed reports, events and a fixed clock; no real agent, vendor or code host.

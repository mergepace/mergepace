# Unstick: recovery when work stops, and your own model keys (design, 2026-12-19)

Owner request (2026-12-19): "I keep intervening manually daily to fix blocked or stopped agents." Decided the same day: Mergepace itself notices stuck work and both explains it and fixes what is safe, for every user; each organization chooses what it wants and may bring its own key or its own agent for it; bring-your-own-key also covers any agent Mergepace runs on its own servers.

> This design amends the Principle "No AI calls on Mergepace's side to decide anything" (AGENTS.md; owner, 2026-12-19), the access design ("Connections": a new kind of connection, a model key) and the simple design (one more question, on Rules). Where they disagree with this file, this file wins for recovery. Nothing here loosens a rule: turning on "Fix what's safe" asks "Looser:" first, and a model never merges, approves, or changes a rule, limit or permission.

## Problem

- **The ways out depend on what is stuck.** On 12–13 Dec this repository and another one stopped for about 7 hours overnight. Each cause was simple once a person looked: a worker whose agent failed at once and gave every task back, flaky tests keeping main red, a fix blocked by a file another pull request held, a branch red only because it was behind. The hourly watch that should have caught it is an agent too, and it was blocked with the rest.
- **The rules already catch most of it.** `internal/stuck` names what is stuck and why; `internal/watchdog` tries one self-heal per stall. When the self-heal doesn't help, the finding becomes a Needs-you line and waits. Nothing works out *which* of the many known causes it is when the facts don't match one rule exactly, and nothing tells anyone outside the app except one server-wide alert address (`MERGEPACE_ALERT_EMAIL`).
- **So a person does it.** Most days the owner reads Today, works out the cause and presses the same few buttons: Hand it out again, pause a connection, Update branch, Run again. Every user with more than one agent will do the same.

## Who has it

- Anyone whose agents run while they are away (the point of Mergepace).
- A team lead who wants a message only when something needs them, with the cause already worked out.
- Self-hosters who want this without sending anything to a service they didn't pick.

## What it does

### The ladder (cheapest first; each step only when the one before didn't help)

1. **Rules** (unchanged, always on, free): `stuck.Find` and the watchdog's self-heals.
2. **Recovery** starts on a stuck thing when either:
   - a watchdog finding carries a NeedsYou line (its self-heal was tried and didn't help), or
   - a stuck item has lasted **Recover after** (default 30 minutes; 10 minutes to 24 hours).

   It builds one **case** for the repository (below), covering every stuck thing in it, asks the organization's **helper** what is wrong and what to do first, checks the answer against the facts, and then, by the mode, does the one action or tells people. At most one check is open per repository; the next one needs a new or changed stuck thing, or the last action's result, and never comes sooner than Recover after. Many items from one cause (main red holds ten pull requests) make one check, not ten.
3. **A person**, with the cause and one button, when recovery may not act, can't tell, or its action didn't help.

### Modes (one question on Rules, normal view)

**When work gets stuck:**
- **Tell me** (default): a Needs-you item and a message with what is stuck, why, and the one button. Nothing is done for you.
- **Fix what's safe, then tell me**: recovery does one action from the safe list, then tells you what it did and whether it helped. Choosing it shows "Looser: Mergepace may hand out tasks again, pause a connection, update a branch, run checks again, end a dead claim and start one extra fixer without asking you."
- **Off**: rules only, as today.

Advanced: **Who works it out** (below), **Recover after**, **Most actions a day** (default 10 per repository, 1 to 50), **Most checks a month** (per organization; see "Cost").

Set per organization, overridable per project and repository through `internal/levels` (locks from above apply as for any setting).

### Who works it out (the helper)

- **Rules only**: no model. The message is the stuck item's own Why and Fix. In Fix mode it does the safe action only when exactly one applies to the oldest stuck thing; otherwise it tells. Always available; the default on a server with no helper.
- **The hosted service's model** (hosted server only): a model the hosted service picks and pays for, counted against the organization's monthly checks. The default for new organizations on the hosted server. A self-hosted server never offers it. So on the hosted server recovery is on by default (Tell me, the hosted model), and Rules always shows the helper in use in the normal view ("Worked out by: the hosted model · Change"), so nobody's case goes to a model provider without it being visible. On a self-hosted server a model is used only once an admin picks one (owner, 2026-12-19: "for everyone").
- **Your own model key**: a **model connection** (see "Your own keys") at the organization level. Mergepace calls it directly.
- **Your own agent**: an existing agent connection. Mergepace starts it in the new **recovery** role with the case as its task; the agent answers with the MCP tool `recovery_answer`. No key is stored for this. A recovery start's access key allows only `start_info` and `recovery_answer`: it can't claim, push, review or merge, so the agent can't do more than a model key could.

### The case (what the helper sees)

Built only from Mergepace's own facts and words, never from outside text:
- the stuck items and watchdog findings for the repository: kind (in fixed words), ref and since. Their Why and Fix go to people, not to the helper, because they can quote test and account names;
- for each thing named: its holds and their reasons, tries used per head, the last starts for it (role, connection kind and number, how each ended, how long), claims and when each last called in;
- the repository's state: main green or red since when, merge stop, pace and limits in use, connections (by kind and number, never their names) and whether each is paused or silent, starts today against the day's budget;
- the **safe actions** that apply, each with its target (`hand_out_again #42`, `update_branch PR #12`), and nothing else.

Never in a case: issue, pull request or commit titles and bodies, comments, review text, CI logs, file contents, names of people, email addresses, secrets. Refs are numbers. This keeps outside text (and any instruction hidden in it) away from the helper, and keeps the case small (target under 4,000 tokens; cut oldest first, and say so in the case).

### The answer

One JSON object, nothing else read:
```json
{"cause": "plain words, at most 2 sentences", "action": "update_branch", "target": "PR #12", "sure": "high"}
```
- `action` must be one of the case's safe actions or `ask_person`; `target` must be the one the case listed with it; `sure` is `high`, `medium` or `low`.
- Anything else (unknown action, target not in the case, malformed JSON, no answer within 60 seconds, the helper's error) becomes `ask_person` with the rules' own Why and Fix. Fail closed.
- `cause` is shown as quoted text, escaped, cut at 300 characters, with no links made from it, labelled "Suggested by <helper name>". It is never read as a fact or an instruction.
- In **Fix** mode an action runs only with `sure: high`; `medium` and `low` tell instead.

### The safe list

Each is something a person with write access can already do with a button, runs through the same function and checks as that button, and is re-checked against fresh saved facts just before it runs (the item still stuck, the target still in the state the case said):

| Action | What it does | Limit |
|---|---|---|
| `hand_out_again` | Hands a set-aside task out again | once per task per day |
| `pause_connection` | Pauses a connection whose last 3 starts ended at once or never called in (stricter, never looser) | once per connection; a person resumes it |
| `update_branch` | Merges the base into a pull request red only from a stale base | once per head |
| `run_again` | Runs a cancelled or flaky check again | once per head |
| `end_claim` | Ends a claim whose run stopped calling in past its quiet time (uses the give-back of #120 once it ships; until then not offered) | once per claim |
| `start_fixer` | Starts one fixer, only while the head still has a fixer try left (it uses one of those tries; it never adds one) | once per head per day |
| `recheck_merge` | Checks a pull request's merge again | once per head |
| `ask_person` | Tells, does nothing | always |

Merging main in and running tests again can also be on through their own settings, which are on by default since 2027-01-01 ([defaults](../defaults/README.md)); that changes nothing about recovery's modes. The first setup offers the helper and Fix mode.

Fix mode, chosen by an admin behind "Looser:", is the opt-in AGENTS.md ("Read-only by default") asks for: `update_branch` and `run_again` write to the repository only in Fix mode.

Never, whatever the helper answers or the mode: merge, approve, close, comment, push, edit a task or issue, change a setting, rule, limit, lock or permission, resume a paused connection, end a merge stop, delete anything.

After an action, recovery waits for the item to clear (the next dispatcher run or event). If the same item is still stuck after Recover after, or comes back within a day, it tells the person, naming what was tried. It never tries the same action twice on the same condition (tries are saved).

### Telling people

- **One Needs-you item** (simple design, rule 3), in the shared set: one sentence (cause), "What Mergepace did" when it acted, one primary button (the fix, or Undo for `pause_connection`), and "Why" with the case and the helper's answer.
- **A message** to the organization's admins who chose it, through the notifier area: one per stuck thing, once (saved keys, as the alert emails do), folded when several arrive within 10 minutes. Until per-person choices ship (Notifiers part 2 and 3), the server's alert address gets them.
- They are a new notification kind, `recovery`, which away mode (`notify.Away`) keeps: a stuck team is urgent.

## Other uses of the helper (owner, 2026-12-19)

> **Amended 2026-12-23** (owner; docs/design/learning): one exception to "never applied by Mergepace itself". Where an admin picked *Try changes and keep what helps*, a prompt suggestion that only adds text for builders or planners may be tried on half the starts. It stays only if the numbers say it helped. Changes to existing text, and any text for the reviewer or security reviewer, still wait for a person.
>
> **Amended 2026-12-25** (owner; docs/design/prompts): **Prompt suggestions** may also read facts about the code: languages, folder names, where tests are, and how many reviews asked for changes in each folder. Never the code itself. Added text that a fixed check stops is never tried by itself; it waits for a person.
>
> **Amended 2026-12-23** (owner; docs/design/errors): two exceptions for the **Errors** use, both in its row below. It may read an error's cleaned text where an organization admin allowed it, and its "same cause" makes a task wait by itself until facts end the wait.

The same helper, the same connection, the same monthly checks and the same rule: only Mergepace's own facts go in, and what comes back is a **suggestion a person applies**, never applied by Mergepace itself, whatever `suggestions.apply` says. Each use is one switch under Rules › Advanced › "What the helper may do" (all on where a helper is set; Rules only does none of them).

| Use | What it reads | What it gives | Where it shows |
|---|---|---|---|
| **Token report** | Usage rollups (tokens per merged pull request by tier and role, runs that did nothing, tasks given back, review rounds), weekly | Up to 3 suggestions, each a setting change or a role-text change with the numbers behind it | Report › Usage, and one Needs-you item: Apply / Skip |
| **Task files** | A task's number, its labels, the files that changed together in the last merged pull requests near the files it names | A suggested file list for the task | The task's row on Today: Use these files / Skip (the planner may also accept it, as with `add_files`) |
| **Approver summary** | The pull request's number, changed file paths and line counts, which checks ran and passed, its merge rule and risk, review rounds | Five short lines for the person who must approve | The pull request's page and its Needs-you item |
| **Prompt suggestions** | Each role's text as Mergepace sends it, the repository's rules for agents (written by its admins), and per role: give-backs by reason kind, review rounds, runs that ended with no work, stuck kinds. Since 2026-12-25 also facts about the code (docs/design/prompts) | A suggested edit to one role's text or one rule for agents, with the numbers that led to it | Rules › Rules for agents: Apply / Skip. A suggestion that would make a rule looser shows "Looser:" first; only admins apply |
| **Errors** (owner, 2026-12-23; docs/design/errors) | A new kind of error from the team's app: its type, file, function, version and counts, and the same for open error tasks. Its text, cleaned, only where an organization admin allowed it | A title, the likely cause, files to look at, how bad, and "same cause as" another error task, which makes this one wait | The task's page. The only use whose answer changes something by itself: the wait, which facts end |

Not for: reviews, security findings, anything that needs code, issue or pull request text, or logs. (Errors has the one exception in its row.) Those stay full agent runs (the reviewer and security roles), which already run on the organization's own agent connection.

## Your own keys

### A model connection

A new integration area, `model` (`integration.AreaModel`), on the shared base like every other adapter:
- **Adapters:** an OpenAI-compatible chat API (base URL + model name; covers many providers and local servers) and an Anthropic messages API. Each is one file, its tests on the conformance kit and one docs page. The core names neither.
- **Stored as a connection** (access design, "Connections") at the organization level: options (base URL, model), the key sealed with the organization's own key (`secret` per-organization keys), audience admins.
- **Shown** as "Key ending …abcd" only; never returned by the API or MCP, never logged, never in an error, never sent to an agent.
- **Checked on save** with one tiny call. A failed call doesn't save and says what to fix ("The key was refused. Copy it again from your provider's page.").
- **A monthly limit** on the connection: most checks a month (default 300). When it is reached, recovery uses Rules only and tells the admins once.
- Calls go through `integration.Client` and `safehttp` (no private addresses unless the server admin allows the connection's host, for local models on a self-hosted server).

### Agents Mergepace runs on its own servers

Agents people start themselves (their own tools, their CI) already use their own accounts: nothing changes.

Any agent the hosted service runs on its own machines for an organization (a hosted worker connection, when offered) runs **only** with that organization's own agent key, stored as an `agent` area connection with the same rules as above. The hosted service never pays for an organization's agents. A self-hosted server's workers keep their machine setup as today.

## Cost

- **Rules only**: free.
- **Your own key or agent**: billed by your provider; Mergepace counts checks per connection and stops at your monthly limit.
- **The hosted service's model**: each organization has a monthly number of checks set by the hosted service's plan (the plan provider, Roadmap's plan plug-in issue). The public code only reads the number; it sets none.
- A check is one case and one answer. Cases are built only on the ladder's triggers, at most one open check per repository, at most **Most actions a day** actions, so a quiet repository costs nothing.

## Checked against the Principles (AGENTS.md)

- **Facts decide; a model only explains and suggests.** The Principle is amended (owner, 2026-12-19): Mergepace may ask the helper an organization chose to explain a stuck thing and to pick one action from the safe list; Mergepace checks the pick against saved facts and the action's own checks before doing it. Merges, approvals, rules, limits and permissions stay decided by facts alone.
- **Agnostic:** helpers are adapters (`model` area) or any agent connection; no vendor or model in the core.
- **Events first:** a check runs when an item crosses Recover after (due work at `since + after`, not a poll) or a watchdog finding gets its NeedsYou line; the helper call is the only outside read, and it isn't to the git host.
- **Save, don't recompute:** cases, answers, actions, tries and results are saved (`recovery_checks`), so a restart never asks twice or acts twice.
- **Scalable:** one open check per repository, per-repository daily action cap, per-organization monthly cap, checks spread by their own due times.
- **Safe with secrets and outside text:** keys sealed per organization and never shown again; no outside text in a case; the answer's free text is display-only.
- **Fail closed:** any doubt becomes `ask_person`; Fix needs "Looser:"; every action is one a person could take, re-checked first.
- **Built for everyone:** one question with a good default; the helper, limits and timing sit in Advanced.

## Out of scope

- Any model decision about merging, reviews, rules, limits or permissions.
- Reading CI logs or code to find a cause (a later idea; it needs the untrusted-text design first).
- Hosted pricing and plan numbers (the hosted service's own repository).
- The hosted service's own pages: its Privacy page names the model provider that receives cases when the hosted model is used, and its website no longer says Mergepace makes no AI calls (it says what this design allows).

## Build order (each its own issue)

1. **Recovery core** (`internal/recovery`, pure): the case from facts, the safe list per item, the answer check, the actions' limits. No I/O, fake clock. `agent-strong`.
2. **Model area and adapters**: `integration.AreaModel`, the OpenAI-compatible and Anthropic adapters, the conformance kit's model checks, docs pages. `agent-strong` (secrets).
3. **Saved state and settings**: `recovery_checks` migration and store; the settings (mode, helper, Recover after, caps) on `internal/levels`. `agent-strong` (migration, settings).
4. **Runner**: due work when an item crosses Recover after or a finding gets NeedsYou; calls the helper; re-checks facts; runs the action through the existing button functions; saves; events. After 1–3. `agent-strong`.
5. **Your own agent**: the `recovery` role text and the MCP tool `recovery_answer`. After 1, 3.
6. **Telling**: the Needs-you item in the shared set and the message through the notifier area (server alert address until per-person choices ship). After 4.
7. **Rules question and Advanced**; adding a model key on Team (test call, "…abcd", monthly limit). After 3.
8. **Hosted helper hook**: the plan provider gives the hosted model connection and the monthly number; self-hosted servers never offer it. After 2, 4.
9. **Docs**: Help "When work gets stuck", the model connection pages, What's new. Last.
10. **Hosted workers use the organization's own agent key**: not built here. It is the hosted service's own (owner, 2026-12-27); the rule above still holds.
11. **Token report** suggestions. After 4, 6.
12. **Task files** suggestions. After 4.
13. **Approver summary**. After 4, 6.
14. **Prompt suggestions** for role text and rules for agents. After 4, 11.

# Mergepace starts the agents (approved 2026-10-31)

> **Amended 2026-11-20** (owner; docs/design/ui, "Layout (amendment, 2026-11-20)"): "Screens" and "The agents you need › Screens" become the **Add an agent** sheet (Claude Code in the cloud in 4 steps with Save and test; chat app, computer, CI, webhook as other ways, from the launcher Specs). Reviewers at once, the planner and the improver move from Rules to **Agents › How much** and **Team › Who works here / More** ("Mergepace runs the team › Screens"). "1a. Team v1" becomes Who works here plus Set up step 4; it sets roles, planner and improver only (who may merge stays on Rules / Set up step 3). Launchers are called connections on screen.

## Problem

Today agents run on fixed timers. A builder wakes every hour, does one task and stops. A reviewer wakes every hour whether or not anything is waiting.

- With nothing to do, each run still starts, clones, reads the docs and stops. That's paid for and wasted.
- With plenty to do, work waits up to an hour for the next tick, and each run does only one task. Throughput is capped by the clock, not by the work or the budget.

Mergepace already knows everything needed to decide better: the pace target (how many agents should work), free tasks, whether main is broken, pull requests waiting for review, and reviews that asked for changes. It should start agents itself, only when there's work, and stop starting them when there isn't.

## What it does

### Launchers

A **launcher** is a way for Mergepace to start one agent. Each repository can have several, each with a **role**:
- **builder** takes tasks;
- **reviewer** reviews and merges, and never takes tasks.

**Agnostic by design.** The dispatcher only knows one interface: `Start(role, reason, startID)`. Each kind of launcher is a small adapter behind it, and adding a new agent or platform means adding an adapter. Nothing else changes: not the dispatcher, the rules, the screens or the prompts' start-ID convention.
- Nothing in the dispatcher names a vendor.
- The facts it reads (CI, reviews, merges) come through the same git-host interface the rest of Mergepace uses.
- Agents that poll for work need no launcher; the pace target and `next_task`'s reasons steer them the same way. (Amended 2026-11-03: a `mergepace work` worker that waits on `/api/v1/work/wait` is started through the `worker` launcher kind; see "Fewer steps to start agents".)

Two kinds in v1:

1. **Claude Code scheduled task (API trigger).** The person adds an API trigger to the scheduled task on claude.ai, then pastes its Fire URL and token into Mergepace. Mergepace starts a run with `POST <fire URL>`, headers `Authorization: Bearer <token>`, `anthropic-beta: experimental-cc-routine-2026-04-01` and `anthropic-version: 2023-06-01`, and body `{"text": "<reason>"}`.
   - The fire URL must be `https://api.anthropic.com/v1/claude_code/routines/<trig_…>/fire`. Anything else is refused.
   - Limits: 30 fires an hour per task (shared with "Run now"), and 100 an hour per account. Mergepace can't see fires sent from elsewhere, so it counts per launcher and treats a 429 answer as "limit reached" for that launcher until the hour resets.
   - Mergepace records the `claude_code_session_id` from the fire response.
2. **Webhook (anything else).** Mergepace POSTs a small JSON body to an HTTPS URL the person gives, signed with HMAC-SHA256 in `X-Mergepace-Signature`. A GitHub Actions `repository_dispatch` relay, a CI job or a script can then start any agent: Codex, Aider, the `mergepace work` worker, and so on. This keeps Mergepace agnostic.
   - The body: `{repo, role, reason, task?, pr?}`.

### When Mergepace starts an agent

A dispatcher runs on every relevant event (webhook, claim, release, merge, CI result) and once a minute as a backstop. For each repository with launchers, in this order:

1. **Stop conditions** (start nothing new): any of these.
   - Main is broken (amended 2026-11-26: no longer stops builders and reviewers, only merges; see "A red main stops merges, not work").
   - Starting agents is paused for the repository.
   - Today's start budget is used up.
   - Quiet hours, a plan limit an agent reported, or a usage budget with no room for the next start's reservation (amended 2026-10-31: [`../usage/README.md`](../usage/README.md), "The dispatcher"). Finishing work (fixer, reviewer, merger, requested changes) may use a budget's reserve; new work may not. The check is made again, atomically, in the transaction that records the start.
   - The hourly fire limit is near.
2. **Fixer for a broken main:** start one builder when main is broken and nobody holds the fix task. That task is "fix main", made by Mergepace and handed out first. While CI still runs on a newer commit on main, wait: the fixer starts only if that run fails.
3. **Reviewer:** start one when a pull request is waiting for a reviewer and no reviewer is already running for it. "Waiting" means: CI passed on its head, can_merge's outcome needs a reviewer agent, and there's no approval for that head yet. At most one reviewer runs per repository at a time. A reviewer started for a head isn't started again for the same head.
4. **Merger for ready pull requests:** start a builder when a pull request's rules say "Agent merges", CI passed, and it's still unmerged. The builder merges its ready pull requests before taking new work.
5. **Builder for requested changes:** start one when the newest review of a pull request asked for changes and nobody holds its task.
6. **Builder for failing CI (amended 2026-11-05, Alex, issue #505):** start one when CI failed on the newest commit of an agent's pull request and nobody holds its task. Task text: "CI is failing on pull request #N … Fix it."
   - Once per commit, whatever its age: the start is found by head, like reviewer and merger starts.
   - Nothing starts while main is broken.
   - A pull request gets only one fixing builder at a time. A builder already started or still running for requested changes (rule 5) or failing CI on it holds back the other rule, so one builder fixes both.
   - It counts as finishing work for the usage reserve.
7. **Builders for new work:** start one builder when all of these hold:
   - the pace target, computed from the agents working (active claims) plus builders started in the last 10 minutes that haven't called in yet, is above that count;
   - there's a free task (next_task would give one);
   - no builder was added since the last merge. The pace grows by at most one agent per merge, the way the pace controller intends, so a one-minute tick can't ramp a repository to its maximum.
   - **Up to the target (amended 2026-11-21, #3080, PR #3154):** while fewer agents work than the pace target and there are at least as many free tasks as agents missing, the last condition doesn't apply either: builders start without waiting for a merge, at most one a minute, until the target is reached. The target itself still moves as the pace controller sets it.
   - **The "Fewest" floor (amended 2026-11-05, Alex, issue #505):** below the repository's "Fewest agents" setting, the last condition doesn't apply: a builder for new work starts each run without waiting for a merge. Still at most one per run, a minute apart, and never a second builder in a run that already started one. At or above the floor, "one per merge" holds, so a tick still can't ramp a repository up to its maximum. With the default of 1, nothing changes.

**No duplicates:**
- One dispatcher run per repository at a time, with a lock held in the database so extra server copies can't overlap.
- Each start is recorded before the request is sent.
- A start that times out is never retried automatically: it counts as pending, and may have started.
- A 429 answer backs off that launcher until the hour resets.

**A start counts as working** when that run calls Mergepace within 10 minutes. A claim isn't required, because reviewers never claim and a builder can lose a race.
- Each start gets a short start ID (e.g. `s-7f3c`), sent in the fire text or webhook body.
- The prompt templates tell the agent to put it at the end of its agent name (`builder-a-s-7f3c`) on every Mergepace call.
- Mergepace matches the call-in on that ID, so other agents' calls never hide a broken launcher. After 3 starts in a row with no call-in, the launcher is marked broken: Setup, the Overview and the Agents page (**Stopped starting**, then **Started again**) show it, and the notification links to the Agents page. It's skipped until a test run of it calls Mergepace; whoever runs the server starts that test (no page has a Test button yet).

### How a run decides to keep going or stop

Builder runs no longer stop after one task. A builder loops:

1. Call `next_task`.
2. If there's no task, or Mergepace says to wait (the pace target is reached, or main is broken), stop.
3. Otherwise do the task, open the pull request, and go back to step 1.
4. Also stop after 3 tasks or 3 hours in one run, so one run never grows too big.

`next_task` answers say why there's nothing to take: "no free task", "pace target reached" or "main is broken". The agent then stops without guessing.

The reviewer reviews every pull request that's waiting, then stops.

### Budget and limits

- A **daily start budget per repository** (default 24 starts), set on the Agents screen, plus the pace target's own limit. (Amended 2026-11-05, Alex, issue #505: it is the setting "Starts a day" on the repository's Settings page, `pace.daily_starts` on the server, default 24, from 1 to 1000 (amended 2026-11-06: 1 to 100,000, "From 1 agent to 1,000 or more"), until the Agents screen's Budget block is built.) When the budget or anything else holds work back, `repo_status` shows why in `held` (for example "Today's 24 starts are used up."), so a stall explains itself without the server log.
- The Agents screen shows today's starts, the budget left, and runs that ended without doing anything (target: near zero).
- The fixed timers stay as a slow backup (every 4 hours) in case a start is missed. With launchers working, they find nothing to do and stop at once.

### Security

- Fire tokens and webhook secrets are stored encrypted (AES-GCM, key derived from `MERGEPACE_TOKEN_KEY`). They're shown once when pasted, never in logs, pages or exports.
- Only repository admins add, change or remove launchers. People with write access can Pause and Resume them; read-only people only see them. Each change goes in the audit log.
- Fire URLs must match the Anthropic pattern above, and webhook URLs must be `https://` to a public host.
  - Mergepace resolves the host once, refuses private, loopback and link-local addresses, and connects to that exact IP. This blocks DNS rebinding.
  - It follows no redirects at all.
- The fire `text` is short and plain: what to do and why, e.g. "Mergepace started you: 2 free tasks in mergepace/mergepace." It never contains secrets. Claude wraps it as untrusted data anyway, so prompts treat it as a hint and always check with Mergepace before acting.
- A leaked token can only start that one scheduled task. But its runs use the owner's Claude usage and that task's 30-an-hour limit, and they act as the owner's GitHub account. Regenerate on claude.ai kills the token. The Agents screen says all of this next to each launcher.

## Screens

The Agents screen (docs/design/ui/mockups/Connect.dc.html) gets a section for each agent: **"Let Mergepace start it"**.
- **For a Claude Code scheduled task:**
  1. On claude.ai, open the task, then Edit, then Trigger +, then API, then Generate token.
  2. Paste the Fire URL and the token here.
  3. Press "Test": Mergepace starts one run and shows when it claims.
- **Webhook:** URL plus a generated secret, with a "Test" button.
- Each launcher shows its role, last start, and status (working, broken: <reason>), plus Pause and Remove (confirmed by owner, 2026-11-01: Remove asks first and deletes the secret; see docs/design/ui/README.md "UX review amendments").
- Setup gets a row "Mergepace can start your agents", with a problem card when a launcher is broken.

Until the UI screens are built, launchers can be added through the API (`POST /api/v1/launchers`, admin only) so dogfooding can start early.

### Usage (amendment, 2026-10-31)

Owner request (owner, 2026-10-31 21:39): "evaluate consumption and estimate consumption so we can dispatch and schedule at better rates". Full design: [`../usage/README.md`](../usage/README.md). What changes here:
- `Start(role, reason, startID, task?, pr?)` also passes the tier (#82) and the start's usage estimate; the start text may name the estimate, as a hint only.
- `dispatch.Facts` gains `UsageFacts` (quiet hours, a reported plan limit, every budget in the repository's chain, the reservation each rule's next start would make; a reviewer start reserves one review per waiting pull request, up to "most reviews per run"). Each start must fit every budget; the runner records the start and its reservation in one transaction under per-level advisory locks, so two server copies can't both pass. Holds are recorded with their codes, and the runner wakes the dispatcher when a window frees up.
- **Usage is counted per hand-out, not per start**: every task handed out (a run's 2nd and 3rd included) reserves its estimate and is checked against the budgets; a run may be told `wait` for its next task. A reviewer's `can_merge` on a waiting head is a review hand-out too. A new-work start reserves setup plus the smallest ready task. Reservations end with the run's final report, its assumed row, or a backstop 3 hours after its last call; with a budget set, runs should report a snapshot before each call to Mergepace, or they can only be stopped by time.
- The builder loop's "3 hours in one run" becomes the setting "most minutes per run" (default 180), with "most usage per run" (required once any usage budget is set). Over a limit, `next_task` and `claim_task` answer `wait` with `Why: run_limit`, and `renew_claim` answers `renewed: false`: push nothing half-done, give the task back and stop. No new status: agents already stop on `wait` (#62's codes gain `usage_budget`, `usage_pace`, `quiet_hours`, `plan_limit`, `run_limit`).
- After 3 review rounds (a setting), the "requested changes" rule stops starting builders for that task; it is set aside for a person.
- Prompt templates (#67) tell the agent to write its start ID and agent name to `.git/mergepace-agent`, so the usage reporter can tie its report to the start; reviewers review at most "most reviews per run" pull requests.
- The Agents screen gets a Budget block (`#budget`) and each launcher shows whether its runs report usage.

### Fewer steps to start agents (amendment, 2026-11-03)

Owner request (owner, 2026-11-03): copying a Fire URL and token per task is too much setup; starting agents must be as simple as possible for anyone, whatever agent, code host, machine or hosting provider, and must hold up under heavy load. Notes: the project doc "agent-setup-paths-2026-11-03". Reviewed the same day by two independent reviewer agents (security; load and fit); their findings are folded in.

Two things always stay with the person, for every vendor: **where the agent runs** (their computer or server, their CI, or the vendor's cloud; never Mergepace's, since Mergepace makes no AI calls) and **the agent's own sign-in** (no vendor lets another app sign in for them). Everything else moves to Mergepace.

The main path is the **runner model** CI systems already use (GitHub Actions runners, GitLab runners, Buildkite agents): a small program runs where the work should happen, signs in once, and waits for work. Starting a CI workflow through the code host is an optional extra for jobs that aren't running until something starts them.

#### 0. Before any of this is built
- **#384** (a key needs write access to be made) and **#388** (keys stop when the maker loses access) are fixed. Every promise below about keys depends on them.
- Approvals and keys follow the self-review rule in "Keys and roles" below.

#### 1. Worker (main path): `mergepace work`

`mergepace work` (UI work item 7, usage U5) works on any machine, with any agent, for any code host, and needs no new code host permission.

**Signing in, without copying a key:**
- **With a browser:** `mergepace login` opens it; the person signs in to Mergepace.
- **Without a browser (a server):** `mergepace login` prints a short code and an address (OAuth device flow, RFC 8628). The person approves it from any browser, a phone included. Against phishing (RFC 8628 §5.4): the approval page shows where the request came from (IP address, rough location, machine name, time) and says "Only enter a code you just got from your own terminal"; no pre-filled link with the code in it; codes have 8+ characters from a 20-letter alphabet without vowels or look-alikes (`BCDFGHJKLMNPQRSTVWXZ`, about 34 bits), last 10 minutes, and polling follows `slow_down`; every key made this way sends the person a notification and goes in the audit log.
- On the approval page (browser or code), the person picks **the repositories and one role** (builder or reviewer). The page lists only repositories where the person has write access, and write access to each picked repository is checked again, fresh, when they press Approve. One login makes one worker key for that role and those repositories; to serve both roles, log in twice (two workers).
- The worker key follows the rules of other keys (needs write, stops when the person loses access, #384/#388). It is stored in a file with mode 0600 (or the operating system's keychain), outside any repository.

**Running:**
- `mergepace work --agent claude|codex|"<any command>"`: when there is work, runs the agent for one start, renews the claim while it runs, gives it back, reports usage, then waits again.
- **The agent never sees the worker key.** For each start the worker asks Mergepace for a **start key**: that start's repository and role only, ending when the start's run ends (claim given back, or 3 hours at most; renewing a claim never extends the 3 hours). Only the start key goes into the agent's environment (`MERGEPACE_TOKEN`, with `MERGEPACE_START_ID`). A prompt-injected agent can at most misuse one start.
- Presets for `claude -p` and `codex exec`; any other command gets the task text on stdin.
- **Tiers (#82) in one worker:** a worker can serve several tiers, each with its own model or command, e.g. `mergepace work --agent claude --light "--model <small model>" --strong "--model <large model>"` (model names are the person's; Mergepace never names one). The worker says which tiers it serves when it waits; the dispatcher offers a start only to a worker serving that tier, or the nearest tier **upward** (light → standard → strong), never downward. A worker with no tiers set serves `standard` only. The start key and `MERGEPACE_TIER` tell the agent its tier, as a hint.
- `--once`: one pass, then exit (for CI jobs, part 2).
- The agent uses the person's own sign-in on that machine. The docs recommend running the worker in a separate VM or container with no access to the person's other files, like a CI runner.
- A start where `next_task` then gives nothing ends at once; the worker goes back to waiting. It counts as called in.

**Mergepace starts waiting workers directly (no code host in between):**
- A waiting worker keeps one request open **to** Mergepace: `GET /api/v1/work/wait`. It goes outward only, so it works behind any router or firewall with no port to open. The server answers within the **wait length**, then the worker asks again.
  - Wait length = the smaller of 50 seconds and (the host's request timeout − 10 seconds), spread ±20%; a server setting, so it fits any host (part "Hosting requirements"). The worker treats any wait shorter than 20 seconds as 20 (it waits out the rest before asking again), so a misconfigured host can't make it reconnect too often.
- The endpoint checks the key's write access and role (fresh, cached at most 60 seconds, the same cache for reconnects; dropped when access is lost) and answers repositories outside the key's scope with the same 404 as unknown ones.
- **A new launcher kind, `worker`**, with no URL and no secret: one row per repository and role, made automatically when the first worker key for it waits. `Validate` checks URL and secret only for kinds that have them.
- **Who is waiting is known:** the dispatcher counts a `worker` launcher as usable only while a live wait exists for that repository and role. With no worker waiting, nothing is started through it (no silent starts against an empty pool).
- **Delivery with acknowledgement:**
  1. The dispatcher records the start as `offered` (role, reason, start ID), as it records every start before sending.
  2. A waiting worker of that role is chosen. The start is claimed for it in one statement (`UPDATE … SET holder = <worker key>, state = 'answered' WHERE id = … AND state = 'offered'`), then written to that worker's open wait.
  3. The worker confirms within 15 seconds (`POST /api/v1/work/ack {start_id}`). The ack succeeds only if, in one statement, `holder = <this worker key> AND state = 'answered'` (then `state = 'sent'`); otherwise it gets `409` and no key. An ack after 15 seconds is accepted if the start is still `answered` and held by that same worker; once re-offered, it gets `409`. **The start key is made only by a successful ack, once per start**, so a late ack after a re-offer can never get a second key.
  4. No confirmation (the connection died, the worker crashed): the start goes back to `offered` (holder cleared) for the next waiting worker, same start ID. After 2 failed offers it becomes `failed`: it frees its place in the daily start budget, the "builders started in the last 10 minutes" count and its usage reservation, and the dispatcher may decide again.
  5. A sweep every 10 seconds re-offers starts still `offered` with a worker waiting.
- **Health per worker, not per pool:** silent starts (acknowledged, then no Mergepace call within 10 minutes) are counted per worker key. After 3 in a row, that key's waits are answered "Your agent isn't calling Mergepace: <what to check>" until it passes "Test", and Setup shows it. The `worker` launcher itself is never marked broken by one bad worker.
- **One wait per key:** a second wait with the same key gets `409` ("This key is already waiting on another machine") and backs off 60 seconds; the event log notes "same key waiting from two places", which can also mean a stolen key.
- When the connection drops, the worker reconnects with back-off and waits again; the dispatcher's once-a-minute run and the 10-second sweep make sure no start is left behind.

#### Keys and roles (self-review rule)
- **By default the check compares keys, not people**, so a person working alone (a builder worker and a reviewer worker, or two CI launchers they added) can still get an agent approval that counts: an approval doesn't count when the approving key, or a start key made from it, is the key that claimed the task behind that pull request. Start keys count as their worker key (or, for CI, as that start event launcher).
- **Stricter, opt-in:** the repository setting `review.other_person` (off by default; only admins change it, and turning it off is a loosening that the confirmation lists under "Looser:") also refuses approvals whose key was made by the same person as the key that claimed the task, or, for a pull request built outside a Mergepace claim, by the pull request's author. People are matched by code host account ID, never by login name. A CI repository key (fallback) counts as made by the admin who made it.
- **Connector approvals are bound to the code host account**, not to the name a session picks: an account whose connector sessions claimed a task in the repository can't approve there through the connector, under any name, and all of one account's connector sessions count as one reviewer. The server-wide access key is bound the same way. With `review.other_person` on, a pull request's builders also include the makers of claims on its changed files (from one claim length before it was opened); an agent pull request no claim links to has unknown builders, so no approval through Mergepace counts (fail closed); and the builders' own GitHub reviews and "Review on" comments don't count. Both are stricter.
- The dispatcher never offers a review start for a pull request to the worker key that built it (nor, with `review.other_person` on, to another key of the same person).
- Start keys carry their start's role; a builder start key can't call `approve_pr` and a reviewer start key can't claim tasks.
- CI start keys (part 2) are bound to their start. A reviewer CI key's approval counts only if the person who added the launcher still has write access (checked fresh at approval).

#### Heavy load (owner, 2026-11-03: "make sure our system handles heavy load")

**Mergepace can run as several server copies** that share the database (claims, sessions, approvals, events, settings and waits are kept there). The targets below are per copy.

- **Target per copy: 10,000 waiting workers across 1,000 repositories.** The load test for each step records memory, CPU, requests per second, and time from "start decided" to "worker acknowledged", and states the machine size it ran on. If a small machine can't hold the target, the docs say the size that does.
- **Cheap waits:** a waiting worker costs one goroutine and its connection buffers; no database connection held while it waits, and one database write when a wait begins and one when it ends, so the limits count over every copy (key checks are cached as above). No per-wait timers beyond the Go runtime's.
- **No stampede:** the dispatcher wakes exactly as many workers as it decided to start (usually one), never "everyone in the repository". Dispatcher runs for one repository are merged to at most one per second.
- **Limits (settings, with defaults):** one open wait per key; at most 100 waiting workers per repository, over every copy; at most 10,000 waits per copy. Over a limit: `429` with `Retry-After`; the worker then falls back to asking every 60 seconds with spread.
- **Deploys and restarts:** every deploy restarts the one copy, so all waits drop at once. On shutdown (SIGTERM) the server stops taking new waits, answers open waits with `503` and `Retry-After` spread over 0–30 seconds, and finishes in-flight acknowledgements. Workers reconnect after a random 0–30 seconds (full jitter), doubling up to 5 minutes while they get `429` or `503` or no answer. Starts in `offered` or `answered` survive the restart in the database and are re-offered.
- **Several copies:** copies tell each other about new starts with PostgreSQL `LISTEN/NOTIFY` (one listener per copy, payload = repository ID only, re-subscribing and re-scanning `offered` starts after any reconnect). With `MERGEPACE_DATABASE_LISTEN_URL=off`, each copy reads the offered starts every 2 seconds instead.
- **Stats:** waiting workers, waits answered, acknowledgements, re-offers, failed starts, 409/429/503 counts and time from start to acknowledgement go to the Report (stats design).

#### Hosting requirements (any provider: Fly.io, Google Cloud, others)

The design names no host. A host that runs Mergepace with waiting workers needs:
- **Always-on CPU** for the server process, also between requests (the dispatcher and sweep run in the background). On request-billed platforms (e.g. Cloud Run's default), use instance-based billing with at least one instance always running.
- **A request timeout of at least 60 seconds** at every proxy and load balancer in front (some default to 30 seconds), or a shorter wait length set to match.
- **A per-instance connection limit above the per-copy wait limit**, set in the host's configuration (connection limits, "concurrency" settings, or the load balancer's).
- **Draining on shutdown** long enough to answer open waits (about 30 seconds).
- **For several copies only:** a direct PostgreSQL connection for `LISTEN` (not through a transaction-mode pooler such as PgBouncer, Neon's `-pooler` address or a managed pooler), and a database that doesn't suspend while copies are listening. Databases that sleep when idle (e.g. Neon's free plan) are fine for one copy.
The hosting guide gets a table of these settings for each host it documents.

#### 2. Start event for CI: Mergepace starts a workflow

A new launcher kind, **start event** (`code_host_event`), for CI jobs, which aren't running until something starts them. Mergepace starts one workflow in the repository through the code host it is already connected to; the workflow runs `mergepace work --once`. Mergepace stores no agent secret for it.

- One adapter per code host, on the integrations base, behind the git host interface (no vendor names in the dispatcher):
  - **GitHub:** `POST /repos/{owner}/{repo}/actions/workflows/{file}/dispatches` on the default branch with `return_run_details: true`, inputs `role`, `start_id`, `reason`. Mergepace stores the returned run ID with the start. Not `repository_dispatch`: that call needs Contents: write.
  - **GitLab:** start a pipeline on the default branch through the API, with the same fields as variables (`MERGEPACE_ROLE`, `MERGEPACE_START_ID`, `MERGEPACE_REASON`), storing the pipeline ID. Until GitLab is a code host adapter, it asks for a pipeline trigger token once (sealed). The docs recommend limiting who may override pipeline variables in the project.
  - **Gitea / Forgejo:** dispatch the named workflow (`/actions/workflows/{file}/dispatches`) with the same inputs.
  - Others (Bitbucket, Azure DevOps) are adapters later, the same way.
- **The GitHub permission it needs, said plainly.** The App permission **Actions: read and write** allows more than starting workflows: re-running and cancelling any run, deleting runs, logs and artifacts, turning workflows on and off, approving workflow runs from outside contributors' forks, and changing the repository's OIDC subject template. It can't change code. It applies to every repository in the installation. So:
  - the permission stays optional; without it the launcher can't be added, and Setup says what accepting it allows;
  - the GitHub adapter calls only `dispatches`, only on the one file a launcher names; it has no other Actions write call, and a test enforces that (amended 2026-11-06: plus `rerun-failed-jobs` on main's newest commit when `ci.rerun_failed_on_main` is on, see "Flaky tests don't stop the team");
  - the docs say to protect deploy workflows with environments that need a reviewer.
- **Opt-in:** the repository turns it on in `.mergepace.yml` (`launch.start_event: true`) and an admin adds the launcher with the workflow's file name; Mergepace checks the file exists on the default branch. (AGENTS.md "Read-only by default".)
- Same start record, start ID, call-in rule (10 minutes) and per-launcher hourly limit as the other kinds; silent starts are counted per launcher here (one workflow file).
- **The workflow file** and the agent's sign-in (a CI secret, e.g. `claude setup-token`) are the person's. Mergepace offers the file on the code host's new-file page, already filled in (UI design, "Files on GitHub"); it never writes it. The template passes inputs to steps only through `env:`, never inside `run:` expressions, and `reason` never holds outside text (no issue titles).
- Self-hosted runners: the docs say to run these jobs only on runners that never run code from outside pull requests; the runner's environment (from the identity token) is shown on the launcher.

**CI jobs sign in to Mergepace without a key (CI identity tokens):**
- `mergepace work --once` sends the job's OpenID Connect identity token (GitHub Actions with `id-token: write`; GitLab CI `id_tokens`) to `POST /api/v1/ci-login` and gets a **start key** for that one start.
- Mergepace checks, offline:
  - the signature against the issuer's published keys. **Issuers are fixed by the server's operator** as an option of each code host adapter (github.com, a GitHub Enterprise host, a self-hosted GitLab URL…); keys are fetched only from those, through `integration.Client`, cached, refreshed at most once a minute when an unknown key ID appears. Never from the token's own `iss`.
  - audience = this Mergepace server's URL; expiry;
  - the repository **and its owner by ID**, not by name;
  - **the token belongs to the run Mergepace started** (claim names below are the adapters' business; the core only sees "run ID, started by Mergepace, workflow file on the default branch"): GitHub `run_id` = the stored run ID, `actor_id` = the App's bot account, `workflow_ref` = `<repo>/<configured file>@refs/heads/<default branch>` (not `job_workflow_ref`, so a reusable workflow from elsewhere can't stand in). GitLab: the stored pipeline ID, `pipeline_source` = trigger or API, `ref_protected` = true, `ci_config_ref_uri` set. A run someone started by hand gets no key.
- **The role comes from the start record, never from the request.** One key per start; each token can be exchanged once, and used token IDs are kept **in the database** until they expire (safe with several copies).
- Only the code host adapter knows each issuer's claim names; the core sees "repository ID, owner ID, run ID, started by Mergepace".
- Rate limited per repository. CI systems without identity tokens fall back to a repository key saved once as a CI secret; that key serves one role, and the self-review rule applies.

#### 3. Other ways in (unchanged)
- **Claude Code API trigger** and **webhook**: today's kinds, for people who already use them.
- A vendor's own trigger (e.g. a Claude Code task with a GitHub trigger) may listen to the workflow's events or a webhook relay; Mergepace doesn't depend on it. Those triggers may have their own limits (Claude's GitHub trigger is in preview with hourly caps), so the docs don't recommend them as the main path.

#### Screens

(Replaced on 2026-11-06 by "Screens" in "The agents you need, set up in one step" below.)

The Agents screen's "Let Mergepace start it" becomes **Add an agent** with three choices, each with numbered steps and a "Test" button:
1. **My computer or server** (recommended): `mergepace login` (browser, or a code for servers), then `mergepace work`; copy one line. Each worker shows its role, machine name, last start and health.
2. **My CI**: the start event plus a ready workflow file per CI system, signing in with the CI's identity token.
3. **A Claude Code API trigger or a webhook** (today's kinds).

Until the screen is built, launchers are added through the API as today.

#### Not in this amendment
- Starting cloud agents that don't call Mergepace by assigning, labelling or mentioning **as the signed-in person** (Copilot, Codex cloud, Jules, Cursor). Needs Mergepace to keep the person's code host sign-in for writes and a different "it started" signal; goes to the Roadmap's "Later" list, with the access design.
- Creating Claude Code tasks or their triggers automatically: claude.ai allows it only on the web.

#### Build order (after #384 and #388; each step with tests, docs and, where it serves waits, the load test)
1. Worker keys: table and migration, one role and chosen repositories per key, key file handling, start keys (per start, role-bound), self-review rule for approvals. (Must land before step 5, so no reviewer start runs without the rule.)
2. `mergepace login` in the browser.
3. `mergepace login` with a device code (phishing protections, notification).
4. `mergepace work` loop, presets for `claude -p` and `codex exec`, tier options (needs #82), `--once`, asking every 60 seconds (no waits yet); docs page with the VM/container advice.
5. `worker` launcher kind and `/api/v1/work/wait` on one copy: live waits, limits, 409/429/503, shutdown draining; load test.
6. Acknowledgement, re-offer, `failed` starts freeing budget and reservations, the sweep, health per worker key; migration for the start states.
7. Stats rows and Report lines for waits and starts; hosting guide's requirements table.
8. Start event launcher kind + GitHub `workflow_dispatch` adapter (run ID stored, dispatches-only test), `.mergepace.yml` switch, workflow template; App permission note in docs/github-app.md.
9. CI sign-in with identity tokens (`/api/v1/ci-login`), GitHub Actions first, then GitLab CI.
10. GitLab and Gitea/Forgejo start event adapters + their CI files.
11. "Add an agent" on the Agents screen. (2026-11-06: steps 6a–6e and the new step 11 in "The agents you need, set up in one step".)
12. (Later, separate) several server copies: claims and sessions in the database, then `LISTEN/NOTIFY`.

### The agents you need, set up in one step (amendment, 2026-11-06)

Owner request (owner, 2026-11-06): "find a better and more user friendly way to provide the users with the agents they need and how to set them up". Alex chose (2026-11-06): all four parts below; tier models come from presets in each agent's adapter; "on my computer or server" and "in my CI" are offered as equals.

**What's still too hard after "Fewer steps to start agents"** (counted on main b771a87): a person has to guess how many builders and reviewers a repository needs and of which tier; there is no install step (the repository is private, so `go install` can't fetch it); one login makes one role, so a solo owner signs in twice and runs two workers; tiers need model flags typed by hand; a headless agent needs permission options (`--allowedTools`, sandbox settings) typed by hand; the VM or container the docs ask for is left to the person; one worker runs one agent at a time. This amendment fixes each of these. It replaces "Screens" in "Fewer steps to start agents"; its build steps go after step 6 there and replace step 11.

Unchanged: Mergepace makes no AI calls and runs no agents itself; the agent's own sign-in stays with the person; worker keys, start keys, the self-review rule, waits, acknowledgements and limits work as designed above.

#### 1. The agents you need (agent plan)

For each repository, Mergepace works out from facts which agents it needs right now, and compares that with what is connected. Plain code, no AI calls; recomputed by the dispatcher's existing runs (no extra code host reads: it uses the cached task list, open pull requests and merge rules).

- **Builders:** the pace target (`pace.Decision`, the number of agents that may work), capped by the number of free tasks. With no free tasks: 0 ("Nothing to build right now").
- **Builder tiers:** the tiers of the free tasks (`route.TaskTier`). The plan asks for at least one builder serving the highest tier present, since work is only started upward (light → standard → strong). With tasks of several tiers, the plan names how many of each, but a worker serving several tiers covers them all.
- **Reviewers:** 1 while any pull request waits for a reviewer agent or to be merged by one; 2 when more than 5 wait, or when the merge rules ask two reviewer agents for any waiting pull request. **Strong** when any waiting pull request needs a strong review (risky files or security alerts, as #476). 0 when the merge rules never ask a reviewer agent.
- **Connected:** live waits and free slots (part 4) per role and tier, plus launchers of other kinds that are working (not paused or broken). An agent counts once, by its key or launcher.
- **The gap**, one line per role: "Builders: need 2 (1 strong) · have 1 standard". Gaps are shown, never blocking: Mergepace never refuses work because the plan isn't met.
- **Where it shows:** the top of the Agents screen; a Setup row ("Agents: the repository needs a strong reviewer and none is connected") only while a gap has lasted 30 minutes (no flapping); `GET /api/v1/repos/{owner}/{name}/agent-plan` (read access, like `repo_status`); the MCP `repo_status` answer gains `agent_plan`. Across repositories (Your repositories, organization and project Overview): one "Agents" column with the worst gap.
- **The plan feeds part 2:** "Add agents" fills the role, tiers and slots of the one command from the plan, so the person doesn't have to work them out.
- Numbers only, no names of models or vendors (the core names none).

#### 2. One command (setup code)

"Add agents" on the Agents screen asks two things, then gives **one line to copy**:
1. **Where will they run?** Two equal choices: **"On a computer or server"** and **"In my CI"**. (Other ways are folded below; see Screens.)
2. **Which agent?** The list comes from the agent adapters' registry (part 5), plus "Any command".

Other ways (folded) are listed from the launcher registry's Specs (#346), not written into the page.

The repositories (default: this one; the person may add others where they have write access), the roles and tiers, and the number of slots are pre-filled from the plan and can be changed on the same screen.

**On a computer or server**, the line is:

```sh
curl -fsSL https://<server>/install -o mergepace-install.sh && echo "<script sha256>  mergepace-install.sh" | <check> && sh mergepace-install.sh BCDF-GHJK
```

(The line is the same on every machine: `<check>` tries `sha256sum -c -`, then `shasum -a 256 -c -`, and on a wrong hash says "The download did not match, so nothing was run." The screen fills in the script's hash; the hash of the list of builds is built into the script.)

or, for the container (part 3):

```sh
docker run -d --name mergepace-worker --restart unless-stopped -v mergepace-worker:/home/worker <image> --code BCDF-GHJK
```

(`<image>` is the operator's `MERGEPACE_WORKER_IMAGE`; the container choice is hidden when it isn't set.)

- **The server serves its own worker.** `GET /install` is a short POSIX shell script; `GET /download/mergepace-<os>-<arch>` serves the CLI built into the server's own image, with `GET /download/SHA256SUMS`. The server refuses to serve `/install` over plain `http` (except on `localhost`). The copied line itself carries the SHA-256 of the script, taken from the signed-in screen, and the hash of the list of builds (`SHA256SUMS`) is built into the script (its `sums=` line), so the check proves the files are the ones the person saw there; a sums file from the same server alone would only catch broken downloads. The line checks the script's hash first (`sha256sum`/`shasum -a 256`); the script then downloads the list of builds, checks it against its `sums=` line, downloads the binary for the machine, checks it against the list, installs it to `~/.local/bin` (no `sudo`), then runs `mergepace setup --server <server> --code <code>`. So the worker always matches the server's version, and nothing depends on the code host's releases or on the repository being public. The screen also shows the steps without `| sh` (download, check, run), for people who don't pipe scripts.
- **The setup code** is made by the signed-in person on the screen, **not** by the terminal (the reverse of the device flow, so there's no code for an attacker to send them). It holds the choices made on the screen (repositories, roles, tiers, slots, agent), works once, for 10 minutes, and only for the person who made it; it's shown only on that screen, never put in a link. Codes use the device-code alphabet and length. Only the first use counts: a second use of the same code cancels the pending request and the screen says "This code was used twice; nothing was approved. Make a new one." Tries per address are limited as for device codes, and wrong codes count against the same limit.
- **Confirmation on the screen.** `mergepace setup` trades the code for a pending request and shows its machine name. The screen that made the code changes to "A machine named <name> (<address>, <time>) used your code. Approve?"; keys are made only when the person presses **Approve** there, with write access checked fresh for each repository. A code used from somewhere else is useless without that click. If the screen was closed, the request also waits on the Agents screen for 10 minutes.
- **One approval, one key per role.** Approving makes one worker key **per role** chosen (builder, reviewer), as before: each key still has one role. One login can now make both. The keys are saved as today (one file per role, mode 0600, outside any repository). Each key goes in the event log, as before.
- **Keys from one approval are one setup group** (recorded on the server). The agents on a machine could read every key the worker holds there, so the self-review rule treats a group as one key: an approval doesn't count when the approving key is in the same group as the key that claimed the task. A solo owner who wants agent approvals that count runs the reviewer from a **separate approval** (another machine, container or CI); the plan's reviewer line and Setup say so ("Your reviewer runs with the builder's keys, so its approvals don't count. Add the reviewer from another machine."). This stays until agents run as a separate user that can't read the keys (part 4, "Agents can't read the keys"); then a group whose worker reports that separation (checked by the worker at start, stated in each wait) counts its roles as separate keys again.
- **Agent sign-in check.** `mergepace setup` then asks the agent adapter (part 5) whether the agent is installed and signed in. If not, in a terminal it prints the adapter's one install or sign-in command and waits for it ("Run `<command>` in another terminal, then press Enter"). Without a terminal (a container started with `-d`, a service) it doesn't wait: the worker waits with its slots marked "agent not signed in" (offered nothing), and the Agents screen shows that state with the line to run, e.g. `docker exec -it mergepace-worker <adapter sign-in command>`; the worker checks again every minute. Mergepace never sees the agent's own sign-in.
- **Restarts:** when keys for the code's choices already exist in the config folder, `mergepace setup` ignores `--code` and starts the worker, so a container restart never reuses the old code.
- **Starts the worker.** `mergepace setup` writes the worker's settings file (agent, tiers, slots, repositories) next to the keys and runs `mergepace work`, which reads it. With `--service`, it installs a user service instead (systemd user unit on Linux, launchd agent on macOS) so the worker starts with the machine; the screen offers it as a checkbox ("Keep it running", under "More choices"). The box shows whether or not the container line is offered; the container line doesn't use it (the container restarts by itself), only the line under "Without a container" does. On Linux a user unit starts at boot only with lingering on: `setup --service` checks `loginctl show-user` and, if it's off, prints `loginctl enable-linger <user>` (which may need an admin) instead of saying the service starts at boot.
- The Agents screen turns to "✓ Connected: <machine> waits for work (builder 2 slots, strong reviewer 1 slot)" at the first wait, as designed for #277's status line.

**In my CI**: unchanged from part 2 of "Fewer steps to start agents" (the start event and the workflow file, signing in with the CI's identity token), with two changes: the workflow file's agent step comes from the agent adapter (part 5), and the screen fills in the roles and tiers from the plan. The one remaining secret is the agent's own sign-in, which the adapter's page names.

#### 3. A ready container

The docs ask to run the worker in its own VM or container; this makes that the default.

- The worker image (the operator's `MERGEPACE_WORKER_IMAGE`, any registry): built from the server's version, with the `mergepace` CLI, `git`, a shell and the common build tools. The worker runs as one user and the agents as another (part 4, "Agents can't read the keys"). Published to the registry the server operator sets (`MERGEPACE_WORKER_IMAGE`); until the repository is public, the server's docs page gives a `Dockerfile` that downloads the CLI from `/download` and checks its sum.
- **Agent CLIs are not baked in** (their licenses and update pace are the vendor's). On first start the container runs the agent adapter's install step, inside the container, from the vendor's official source, into the volume; the agent's sign-in is kept in the same volume. Updating the image never loses either.
- Runs as non-root users, no host folders mounted, only the named volume; the docs say so and warn against mounting the home folder or the Docker socket. Limiting the network (for example to the git host, Mergepace and the agent's vendor) is the container's job: the docs give an optional allow list; without it the network is open, and the screen says so.
- A `compose.yaml` on the same page for people who prefer it; the image needs Docker or Podman (any machine that runs them: a VM, a home server), because its named volume must start with the image's `/home/worker` copied in; volumes that start empty and owned by root (Kubernetes, Fly, ECS) don't work.

#### 4. One worker, many slots

- One `mergepace work` process serves **every role it has a key for** and up to **N slots** at once (`--slots N`, default 1; "Add agents" fills it from the plan, at most 8). A slot runs one agent start at a time.
- **One wait per key stays.** A process keeps one wait per key (so at most one per role); the wait says how many slots are free for that role and which tiers they serve. Mergepace may offer up to that many starts on one wait (each with its own start ID, acknowledged one by one, as designed). The per-repository and per-copy wait limits count **slots**, not connections, so 8 slots on one machine count as 8 waiting workers. A key covering several repositories counts its free slots against **each** of those repositories' limit of 100 (the same slots can be offered for any of them), and once against the copy's limit of 10,000.
- **No gap between offers:** while a wait carries offers, the worker's free slots stay counted as waiting (minus those offered) until the worker opens its next wait, which it does at once after reading the answer; the dispatcher treats a key that answered an offer in the last 15 seconds as still waiting. So a worker with free slots never looks empty between two waits.
- **Agents can't read the keys.** In the container, and on machines where an admin made a separate agent user (`mergepace setup --agent-user <user>`, which needs root once), the worker runs each start as that unprivileged user that can't read the worker's config folder or other slots' folders; the start key is handed to it in its environment only. A plain install (no `sudo`) runs agents as the same user as the worker, the worker says so at start and in each wait, and the setup group rule (part 2) applies.
- **Each slot works in its own folder** (a fresh clone or git worktree per start, removed after), so two agents on one machine never edit the same files. Each start still gets its own start key; the worker keys stay in the process.
- Slots of both roles share the machine: a builder slot and a reviewer slot never take the same pull request (the self-review rule already refuses a review offer to the key that built it; the process also refuses a review of a pull request one of its own builder slots made).
- **Health and stats per slot**: the Agents screen shows one row per machine with its slots (role, tier, busy or waiting); silent-start counting stays per key.
- Mergepace still decides how many agents work (pace and plan); slots are only the most a machine accepts. The worker never starts anything by itself.

#### 5. Agent adapters with presets (`Area: agent`)

Today `cmd/mergepace/work.go` names `claude` and `codex` in the core. They move to **agent adapters** on the integrations base, a new area `agent` (an `integration.Spec` with options and a docs page, registered in the agent registry, tested with the conformance kit). Adding an agent is one adapter, its tests and one docs page. Each adapter gives:

- **How to run one start headless**: the command and arguments, where the task goes (after `--`, or on stdin).
- **Headless defaults**: the narrowest tool and sandbox options the agent offers that still let it edit files in its folder, run commands, push and call Mergepace. Agent options can't limit the network; that's the container's job (part 3). The screen shows the defaults and says plainly what they don't limit. When the person's `--args` replace or widen them, the screen and `mergepace setup` list what gets looser under "Looser:" before the worker starts.
- **A tier preset**: which model or setting the adapter uses for `light`, `standard` and `strong`. This amends "model names are the person's; Mergepace never names one" (above and in docs/worker.md): the **core** still names no model; an **agent adapter** may ship a preset, which the person sees and can override. Model names live **only** in the adapter (vendor code), never in the core or settings; pages show the adapter's own text ("strong: <the adapter's name for it>") and each start record keeps the model the worker actually passed, since vendor aliases can change silently; adapters use the vendor's stable aliases rather than dated model IDs where the vendor offers them, so a new model doesn't need a Mergepace release. `--light`, `--standard`, `--strong` override the preset. "Any command" has no preset: it serves `standard` unless the person sets the others.
- **Install and sign-in checks**: one command each, run by `mergepace setup` (part 2) and the container (part 3), and the vendor's page for the sign-in a CI job needs.
- **Usage reading**: the usage collector for its output (today's `claude` and `codex` collectors move here).
- **CI step**: the lines the CI workflow file uses to install and run the agent.

#### Screens (replaces "Screens" in "Fewer steps to start agents"; wins over the Connect mockup where they differ)

The Agents screen, top to bottom:
1. **What this repository needs**: the plan's gap lines (part 1), each with "Add" when something is missing; "Everything it needs is connected" otherwise.
2. **Your agents**: one row per machine (with its slots) or launcher, as #275/#276, plus Pause/Resume.
3. **Add agents**: where (computer or server · CI, equal) → which agent → the pre-filled choices → the one line with Copy, the "without `| sh`" steps folded below, the "Approve?" confirmation, and the status line.
4. **Other ways** (folded): the other launcher kinds, listed from the launcher registry's Specs (#346), each with its docs page.
5. **Access keys** (#276).

#### Build order (after step 6 of "Fewer steps to start agents"; each with tests and docs)
- 6a. Agent adapters (`Area: agent`): move today's `claude` and `codex` presets, usage collectors, headless defaults and tier presets out of `cmd/mergepace`; registry; conformance tests.
- 6b. Agent plan: compute, API, `repo_status.agent_plan`, Setup row with the 30-minute rule.
- 6c. Slots and several roles in one `mergepace work` process: settings file, agents as a separate user, setup groups in the self-review rule, one wait per key with free slots, several offers per wait, a folder per start, limits counted in slots; load test with slots.
- 6d. `/install`, `/download` with sums, setup codes, `mergepace setup` (pending request, Approve on the screen, both role keys, agent checks, `--service`).
- 6e. Worker container image and `Dockerfile`/`compose.yaml` docs page.
- Step 11 becomes: the Agents screen as above (plan, Add agents with the one line, Other ways).

### Mergepace runs the team (amendment, 2026-11-06)

Owner request (owner, 2026-11-06): "All this orchestration should be handled by us for the user. Is there a way to not make it so complicated?" Alex chose (2026-11-06, "go with what's best", then "do it"): all four parts below, with the planner role narrow and off by default. This changes the product line ("roles live in the team's own playbook"): Mergepace may now start a third role, the planner, the same way it starts reviewers. Still no AI calls on Mergepace's side.

**Why:** Mergepace's own team needs 7 pieces a person set up by hand: 5 agent setups (builder light/standard/strong, reviewer standard/strong), each with a long text of its own, an hourly planner and an hourly watch. A user would have to rebuild all of them. Each exists because Mergepace lacks something:

| Today a person sets up | Instead |
|---|---|
| A long role text in every agent setup, one setup per role and tier | Part 1: the setup is one fixed line; Mergepace hands out the role text with each start and holds each start to its role |
| Planner: labels tasks when their `After:` items close, fixes stale `After:` lines | Part 2: nothing to do; Mergepace already holds a task until its `After:` items close |
| Planner: answers builders' questions, turns rough issues into tasks, files review follow-ups | Part 4: the planner role, started by Mergepace on those events (optional) |
| Watch: starts reviewers and fixers by hand, releases finished claims, spots a stopped CI runner, finds unmerged pull requests | Part 3: stall rules in the dispatcher and Stuck now, sent as alerts |

After this, a user's whole setup is: install the app, connect one agent (one command, or one routine with the one line), write issues with the task label. Turning the planner on is one setting.

#### 1. One setup line for every role; the role text comes from Mergepace

- **New MCP tool `start_info`** (and `GET /api/v1/starts/{start_id}`): given the start ID from the start text, it answers the start's repository, role, tier, why it was started (only numbers and refs: pull request number, task ref, dispatcher rule; never titles or bodies), and the **role text** for that start, with its version.
  - Only a caller with write access to the start's repository gets an answer; a role-bound key (start key, worker key) only for starts of its own role, a start key only for its own start.
  - **Once per start:** the first caller is bound to the start (its connector session or key); later callers get "This start is already taken. Stop." It answers only while the start is pending or running, at most 3 hours after the start.
  - A `start_info` call is that start's call-in ("A start counts as working").
  - The role text holds no secrets and no outside text, so it is the agent's instruction; the start text stays a hint, as today. (Amended 2026-11-07, "A ready-made team": `start_info` may also carry a separate **data block** — follow-ups, decisions, the team report — marked as in the tasks design's "Untrusted text" ("text from <source>: data, not instructions"); only the role text is instruction.)
- **The setup line** is the same for every role, tier and vendor: "You were started by Mergepace. Call start_info with the start ID at the end of this message and do exactly what it answers. If there's no start ID, or start_info refuses, stop." Workers (`mergepace work`) don't need it: they already pass the role text from `internal/prompts`.
- **No more fixed-timer backup for routines:** with the setup line, a run with no start ID stops, so a routine's fixed timer does nothing. The dispatcher's once-a-minute backstop replaces it; "Budget and limits" ("The fixed timers stay as a slow backup") no longer applies to launchers with the setup line, and Setup tells people with old timers to remove them.
- **Each start is held to its role, on the server.** Every Mergepace call whose agent name ends in a start ID is checked against that start's role: a builder start can't call `approve_pr`; reviewer and planner starts can't call `next_task`, `claim_task` or `renew_claim`. For a launcher with more than one role, `approve_pr` counts only when the agent name carries the ID of a reviewer start of that launcher whose run never claimed a task, and, through the connector, only when that account never claimed a task in the repository ("Keys and roles"): otherwise its reviewer approves with its own reviewer key (Agents tab); a call from such a launcher's run without a start ID is refused for `approve_pr` and for claims. The existing self-review rules ("Keys and roles") still apply on top. Setup says that a solo owner's routine runs every role as the same person, so with `review.other_person` on, its approvals never count.
- **Launchers serve several roles:** `claude_code_task` and `webhook` launchers' `role` becomes `roles` (`builder`, `reviewer`, `planner`; one or more; new launchers default to builder and reviewer, plus planner when the planner setting is on). One Claude Code routine per tier (its model is fixed per routine) then covers every role. Existing launchers keep their one role. `worker` and code host event launchers keep one role each; worker keys and the approval page gain the role `planner`, and "Add agents" offers it when the planner setting is on.
- **The role texts grow** (in `internal/prompts`, shown in docs/prompts.md) to cover what the long hand-written texts do today, written once for every user:
  - builder: by the start's reason: fix requested changes or failing CI on pull request #N (claim the files the pull request changes plus new files only), fix main, merge a ready pull request, or new work through `next_task`; a question it can't settle goes on the issue as "Question: …" plus the question label (part 2), then `release_claim`; up to 3 tasks or 3 hours; never edit the repository's agent rules (AGENTS.md, CLAUDE.md), `.mergepace.yml` or CI files unless the repository's own rules (AGENTS.md or CLAUDE.md) say it may (a task's `Paths:` line never does);
  - reviewer: review the pull request its start names, then take further waiting pull requests one at a time through review hand-outs (part 3), up to 3; blocking findings only for wrong behaviour, security, missing tests, "Done when" not met, a break of the repository's rules or design; the rest under "Follow-ups (not blocking)" in the same comment; `approve_pr`, and when it refuses, say so on the pull request;
  - planner: part 4.
- Each text tells the agent to read the repository's AGENTS.md or CLAUDE.md and the repository's instructions setting; rules for agents (projects design, step 13) add to it when built. Notes about one person's environment (for example "GraphQL is blocked") belong in that repository's AGENTS.md, never in Mergepace.

#### 2. Ready is a fact, not a label someone keeps up

- **Label a task when it is written.** Mergepace already holds a task until every item in its `After:` line is closed, so nobody has to add the task label at the right moment. Setup, the guide and the connect screens say so. Stuck now's `waiting_done` (a task whose `After:` items closed but has no task label) now says "Add the task label: it was left off when the issue was written."
- **The question label** (setting `question_label`, default `needs-answer`, 1 to 50 characters, must differ from the task, urgent, strong, light and plan labels): an issue with it is never handed out, whatever its other labels. Removing the label hands the task out again. Builders add it (part 1); the planner may answer it (part 4); a person always can. Renaming or clearing the setting is listed under "Looser:" (issues with the old label would be handed out); a value Mergepace can't read counts as `needs-answer`.
- **In "Waiting for you"** (UI design, "One Waiting for you" gains "a question on a task (question label)") a question shows with a link to the newest "Question:" comment and how long it has waited, when the planner is `off`, or the planner answered "Needs a person", or no planner answer came within 30 minutes.
- The task checker (#156) still flags task issues with no `Paths:` line or "Done when".

#### 3. Stalls are Mergepace's job (replaces the watch)

Changes to the dispatcher and to Stuck now (internal/stuck). One item per pull request or repository, never two for the same cause:

- **Reviewers per pull request** (fixes #627, "pull requests wait for review for hours when the reviewer started for them reviewed another one"): rule 3 changes from one reviewer per repository to up to `review.parallel` reviewers (default 2, 1 to 5), never two for the same head. A reviewer takes each further pull request through a **review hand-out**, as the usage design's reviewer hand-outs do: only a `can_merge` call from a reviewer start (agent name with a reviewer start ID), or from a connector session whose account never claimed a task in the repository, hands that waiting head out; a builder's `can_merge` never does. A head handed to a running reviewer isn't handed out or started for again, and rule 3 counts hand-outs, not names. A hand-out ends when that reviewer's run ends (final report, or its start's 3 hours) or after 30 minutes with no approval or review comment on that head; the head can then be handed out or started for again. While no reviewer has started or been handed a waiting head, Stuck now shows `review_not_started` for it instead of `review_waiting`.
- **Claims of silent starts** (#542, a claim outlives the run that made it): a claim made under a start ID with no Mergepace call under that start ID for 15 minutes, whose task's pull request is open on a head pushed after the claim, is released (event `claim_released`, reason `start_silent`). Claims not made by a start keep their expiry. Claims are in memory today, so this is restart-safe only once claims are (#489).
- **A start rule that can't start** because no launcher can serve it (none, broken, or paused) for 20 minutes: Stuck now `start_blocked` with the fix ("Fix or add a launcher for reviewers"). Intended holds (budget used up, quiet hours, pause) stay `held` lines, not items.
- **Limits that hold work back** (accepted idea #878): once a day per repository, admins are notified (through the notifications list, the digest and the status issue, as for the other stalls) when the daily start budget (`pace.daily_starts`) reaches 80%, and when it is used up, saying when it resets. Another hold (`review.parallel`, CI, a limit set by the repository) that has kept waiting work (a pull request with changes asked, a review waiting, a ready task) waiting for more than 30 minutes is one notification too, and clears when the hold ends. Holds a person chose (quiet hours, pause, away mode) never notify. The repository's page shows the same as a banner, like `budget_held`. The one action is "Raise the limit": a choice list with the current value preselected and higher ones under "Looser:". It only reports; nothing loosens unless an admin picks a higher value.
- **Merging that fails:** with "Mergepace merges" on and a merge tried, `merge_failed` replaces `approved_not_merged` for that pull request and carries the code host's answer. Merging keeps today's retries (`mergeSoon` once, then every 10 minutes per commit).
- **CI not moving:** `ci_not_started` (kind name kept for the API) also triggers a hold: while it shows, Mergepace starts no new work (fixing and reviewing still start), and `held` says why. The hold clears when a run on the repository starts a step, or when a person presses "CI is fixed" on the item; after 6 hours it stops holding work and turns into a Setup problem.
- **Questions waiting for a person** (accepted idea #504): a task issue labelled `needs-answer` (the label name is a repository setting, default `needs-answer`) is a Stuck now item `needs_answer`, with how long it has waited (since the label was added) and the fix "Answer the question on the issue, then remove needs-answer and put the task label back." It is read through the task source (`route.TaskSource`), so other trackers can say the same, and it is capped like the other lists (`stuck.MaxItems`). It never hands the issue out and holds nothing.
- **Alerts:** `main_red` over 30 minutes, `ci_not_started`, `start_blocked`, `merge_failed` and a broken launcher reach the person, one alert per item until it clears: through the opt-in status issue per repository (UI review amendments, "When you're away") once that is built, later through notifiers on the integrations base (push, email, chat).
- What stays with a person's own scheduled task, not the product: fixing Mergepace's own code when it misbehaves (Mergepace's own repository only).

#### 4. The planner role (optional, off by default)

- **Setting `planner`:** `off` (default), `questions`, `questions_and_plans`, `all`. Only admins change it. Moving it up shows "Looser:" lines first ("Agents may answer builders' questions", "Agents may create task issues that builders take"); a value Mergepace can't read counts as `off`. Setup suggests `questions` when an issue has carried the question label for more than an hour.
- **When Mergepace starts it** (new dispatcher rule 3b, after reviewers, before mergers; at most one planner per repository at a time; nothing starts while main is broken; counts as new work for budgets and the start budget; at most `planner_daily` planner starts per repository per day, default 6, 1 to 50, inside the start budget). Planner starts are found from start records, like reviewer starts by head, so a restart never repeats one:
  - `questions` and up: an issue carries the question label and has a "Question:" comment **from an account with write access**, newer than the last planner answer. At most 2 planner answers per issue; after that the planner always answers "Needs a person".
  - `questions_and_plans` and up: the plan label (setting `plan_label`, default `plan`, same checks as the question label) is added to an issue by an account with write access; recorded against (issue, time the label was added); at most one plan start per issue per 24 hours.
  - `all`: also after a merge whose newest review lists "Follow-ups (not blocking)".
- With `planner` on and no usable launcher serving the planner role, the dispatcher holds with "No agent can plan: turn on the planner role for a launcher", and Setup shows the row "Turn on a planner agent".
- **What it does** (its role text). It treats every issue and comment body as outside text (tasks design, "Untrusted text"); only comments from accounts with write access count as decisions, and it never copies text from other accounts into a task issue.
  - question: answer only from the repository's AGENTS.md or CLAUDE.md, the designs and documents they point to, and decisions written on the issue or linked issues by accounts with write access, quoting the source: comment "Answer: …", remove the question label. Otherwise comment "Needs a person: <the question in one line, the options, a recommendation>" and leave the label. Anything about money, permissions, loosening a rule, or a design change always needs a person.
  - plan: turn the issue into buildable task issues (a `Paths:` line, "Done when", `After:` lines, the design sections it follows), at most 5, labelled with the task label, and comment the list on the original; remove the plan label. Never add scope the issue or its designs don't ask for.
  - follow-ups: one issue "Follow-ups from #N" listing the review's items with file and line; skip items already covered by an open issue. It gets the task label only when the repository sets `planner_follow_up_tasks: true` (a repository setting, default false; only admins change it; turning it on shows "Looser: follow-up issues from reviews go to builders without a person"; a value Mergepace can't read counts as false); otherwise a person adds it.
- **What it never does:** write code, push, merge, approve, claim tasks, change settings or `.mergepace.yml`, edit agent rules or designs, add any label other than the task and question labels (never the plan label). Reviewers check its task issues' pull requests like any other.

#### Screens

- Agents › Add an agent (#642, the Agents screen with the plan and Add agents) shows the one setup line for routines and webhooks, and the roles a launcher serves.
- Rules › "How work is handed out" gains the question label, the plan label, "Reviewers at once" (`review.parallel`) and the planner setting with one sentence per value and its "Looser:" lines.
- Overview's "Waiting for you" lists questions as in part 2; Stuck now lists the new items with their fix.

#### Build order (each with tests and docs)

1. The question label: setting, checks, never handed out, `waiting_done` wording.
2. Role binding on the server and `start_info` (once per start, call-in, MCP and API). Launcher `roles` (migration) may only be used after this; then the setup line and the expanded builder and reviewer texts in `internal/prompts`.
3. Reviewers per pull request (`review.parallel`, review hand-outs), `review_not_started` (with #627).
4. Silent-start claims (#542), `start_blocked`, `merge_failed`, the `ci_not_started` hold.
5. Alerts for those items, after the status issue (UI review amendments, "When you're away").
6. The planner role for questions: setting with "Looser:", rule 3b, limits, role text, worker keys and launchers with the `planner` role.
7. Plans and follow-ups for the planner.
8. Screens: the setup line and roles in #642, the Rules settings, "Waiting for you".

### Flaky tests don't stop the team (amendment, 2026-11-06)

Owner request (owner, 2026-11-06, issue #707). On 2026-11-06 a race in one test turned main red (run 42293690192); every start but the fixer was held for about 30 minutes, and #624 is another flaky test. With many agents, flaky tests become the main cause of a red main: each one stops all new work.

**A flaky failure** is a CI job that failed and then passed **on the same commit**, with no change in between. Nothing else counts (a pass on a later commit may be a real fix). **Not a flaky failure (amended 2026-11-21, #2663, PR #3184):** a job whose every failed attempt before the pass only says the runner failed (lost runner or cancelled run, and no other failure) records no `flaky` event; if any failed attempt has another failure, or its annotations can't be read, it counts as flaky. A red main from a lost runner still stays red.

- **Detect.** The CI adapter reports every attempt of a job on a commit, not only the newest (for GitHub: check runs listed with `filter=all`, and the workflow run's attempts). Mergepace records each fail-then-pass on one commit as a `flaky` event: repository, commit, job name, and the failing test names when the adapter can read them (GitHub: check run annotations; any CI: a JUnit report the job uploads, optional). Without test names, the job is the unit, and every text below says "matched by job only".
> **Amended 2027-01-01** (owner; [defaults](../defaults/README.md)): the re-run on main and the two on pull requests are on by default where the code host already lets Mergepace write to CI, after the repository was told. Where this section says "opt-in" or "off by default" about them, that design wins. `flaky.issues` stays off.

- **Re-run once before calling main red** (opt-in in `.mergepace.yml`: `ci.rerun_failed_on_main: true`, off by default, because it writes to the repository's CI). It needs the code host's permission to re-run jobs (GitHub: the optional App permission "Actions: read and write", which applies to every repository in the installation; Setup lists what it allows, as in "Start event for CI" above). With it on, when main's newest commit fails, Mergepace re-runs only the failed jobs, once per commit:
  - while the re-run runs (at most 30 minutes), main counts as broken as today: new work holds, finishing work goes on;
  - re-run passes: main is green, the event is `flaky`, no fixer starts;
  - re-run fails, isn't allowed, or doesn't finish in 30 minutes: main is red as today and the fixer starts.
  - The GitHub adapter's Actions write calls become exactly two: the start event's `dispatches` (unchanged) and `POST /repos/{owner}/{repo}/actions/runs/{run_id}/rerun-failed-jobs`, only for a run of the default branch's newest commit, only once per run, only with the setting on. The test that enforces "no other Actions write call" lists both. (Amends "Start event for CI" above and docs/github-app.md.)
  - Off, or without the permission: today's behaviour, plus the fixer's start text says when the same test (or job) also failed and passed on one commit before ("This test was flaky before: make it reliable, don't just retry it").
- **A task per flaky test.** Opt-in in `.mergepace.yml`: `flaky.issues: true` (off by default; needs the optional "Issues: write", like the status issue). The first `flaky` event for a test (or job) opens one task issue through the repository's task source: title "Flaky test: <name>", the commits and runs, `Paths:` from the test's file when known, "Done when: the test passes 50 times in a row under the repository's own stress check". Later events add at most one comment a day, under the same opt-in. Without it, Stuck now shows `flaky_test` with the same text to copy.
- **Quarantine is the repository's choice, never Mergepace's.** Mergepace never skips, retries (beyond the opt-in re-run on main) or ignores a test on its own: that would loosen what "tests failing → don't merge" means. A repository may list known-flaky tests in its own CI config; Mergepace only shows how often each still fails.
- **Pull requests.** A PR whose CI failed only in tests (or jobs) that were flaky on main in the last 7 days gets the reason "probably flaky" in rule 6's start text, so the builder re-runs or fixes the test instead of changing its own code. Rule 6 still starts once per commit.
- **Fix-main PR first (bug #693).** While main is broken, rule 3 still starts a reviewer for the open pull request of the fix-main task, ahead of every other review, and rule 4 may merge it. Other reviews keep waiting until main is green, as today.
- **Numbers.** Report and Stuck now: flaky tests in the last 7 days, how many main and PR runs each broke, minutes of held work they caused. Stats suggestion: "Test [X] failed [5] times and passed on re-run: fix it, it held agents for [2 h] this week."

**Re-run a pull request's stopped CI once (amendment, 2026-12-07, #6139).** Opt-in in `.mergepace.yml`: `ci.rerun_stopped_on_pulls: true`, off by default, because it writes to the repository's CI; it needs the same permission as `ci.rerun_failed_on_main` (GitHub: "Actions: read and write").

- When the newest commit of an open pull request has a workflow run that ended `cancelled` or `startup_failure`, with no failed job, and no newer push replaced it, Mergepace re-runs it once. A run on its second attempt or later is never re-run again.
- It acts on the CI event Mergepace already receives; no timer.
- If the run stops again, or the code host refuses, Stuck now says so and "Run again" stays a button. The "run it again" text says whether the setting is on.
- The GitHub adapter's Actions write calls stay the same two (`dispatches` and `rerun-failed-jobs`): this adds a second case for the second call, and the test that enforces "no other Actions write call" lists both cases.
- It never loosens anything: a cancelled run never counts as passed.

Build order (after #693): 1. `flaky` events (all attempts), test names when the adapter has them, Stuck now `flaky_test`, Report numbers. 2. "probably flaky" start texts. 3. `ci.rerun_failed_on_main` with the permission check, the Setup row and the adapter test listing both Actions write calls. It never loosens anything: main is only green when its tests passed on that commit. 4. `flaky.issues`.

### From 1 agent to 1,000 or more (amendment, 2026-11-06)

Owner request (owner, 2026-11-06, issue #709): "People could have 1 agent or 1000 agents… 1000 or more." "Fewer steps to start agents" already targets 10,000 waiting workers per server copy. This section covers the **whole flow** at both ends. Every limit below is a setting with a default, inherited across levels like any other; whenever a number it needs isn't known, Mergepace keeps today's behaviour (or holds, where it says so), never something looser.

#### One agent

- **The problem:** one setup (one worker, or one routine) builds. The dispatcher never offers it a review of its own work ("Keys and roles"), and approvals from the same setup group don't count, so on "A reviewer agent" rules nothing would ever merge.
- **Decision (owner, 2026-11-06, "what's best"): a person approves, Mergepace merges.** When Setup sees that no reviewer whose approvals count can serve a repository (no launcher or worker key in another setup group), it shows the row "Your one agent can't approve its own work" with two choices:
  1. **"I'll approve"** (default): agent pull requests that would need "A reviewer agent" need "People, 1" instead. The person approves on the code host; with "Mergepace merges" on, Mergepace merges after CI passed. This is stricter, so it needs no "Looser:" line.
  2. **"Add a reviewer that counts"**: a reviewer from another machine, a container with its own approval, or CI (`mergepace work --once` in a workflow, CI sign-in).
- "I'll approve" stays until an admin changes it. Going back to "A reviewer agent" is a loosening: admin only, confirmed with "Looser: agent pull requests merge with an agent's approval", in the audit log. It never changes on its own when a reviewer appears; Setup only suggests it then.
- A self-approving single agent is not offered: it would loosen the self-review rule.
- One worker with one slot takes starts in the dispatcher's order (fix main, then fixes, then new work). Its pace target is 1.
- The guide's first page is the one-agent path; the setup test (#706) measures it: 10 minutes or less to the first merged pull request.

#### 1,000 agents and more: where the flow stops scaling, and the answer

1. **How fast work can merge.** Merging itself is quick; the limit is what each merge needs. With "branches must be up to date" on the code host, every merge makes the other open pull requests re-run their CI first, so a repository merges about 60 ÷ (median PR CI minutes) pull requests an hour; without it there's no hard ceiling, but conflicts grow.
   - Mergepace measures **merges an hour that are possible** (from the up-to-date rule and median PR CI time, over the last 7 days) and the **median hours from claim to ready** (CI passed and approved). The pace target is at most ceiling × median hours to ready, so more builders than can merge don't make stale pull requests. `held` says "Merging is the limit: about [12] an hour. More agents would wait." When either number is unknown (fewer than 20 merges in 7 days), today's pace applies.
   - **Batching through the code host's own queue** (GitHub merge queue, GitLab merge trains): a merge-queue adapter on the integrations base (`Area: merge`). With it on, Mergepace adds allowed pull requests to the queue instead of merging one by one; the queue tests them together and removes the one that breaks. For GitHub, adding to the queue is the GraphQL `enqueuePullRequest` mutation (no REST call exists), and the repository's CI and Mergepace's own check must also run on `merge_group` events, or the queue stalls; Setup checks both. Where the code host has no queue for the repository, Mergepace's own merge train does the batching (amendment 2026-12-05, "Merge train when the code host has no queue").
   - Without a queue: the stats suggestion "Each merge waits for [9 min] of CI: make it faster or use the merge queue" when merging is the limit.
2. **The code host's limits.** Two separate budgets:
   - **Mergepace's own** (one per installation; GitHub: 5,000 to 15,000 calls an hour, plus secondary limits of about 100 requests at once and about 80 content-creating requests a minute / 500 an hour): its reads are cached and conditional (#573); writes (comments, labels, merges) are counted against the secondary limits. Under 10% left of the hourly limit, at 80% of the writes it counted against a secondary limit (GitHub sends no remaining count for those), or after any secondary-limit answer, Mergepace starts no new work until the reset; `held` says "The code host's API budget is low until [time]." Finishing work keeps going.
   - **The agents'** (each agent's own `gh` calls use the person's token, a limit Mergepace can't see): role texts tell agents to read pull request state, checks and verdicts from `can_merge`, `repo_status` and `start_info` before calling the code host, and to report a limit answer through `report_usage` with the new end code `code_host_limit` (optional `resets_at`); it is not `plan_limit`, which means the agent's own plan. Mergepace then holds starts until the reset (or 1 hour without `resets_at`), recorded as `start_held` with `code_host_limit`: for a waiting worker, only the access key of the worker whose run reported it (in every repository that key serves); for other launchers, the launcher. Anyone who may report usage for that start can also lift the hold. At 1,000 agents the secondary limits on creating pull requests and comments are what stop work first: the pace counts pull requests and comments created per minute per author account (the code host's limit is per account, and its webhook names only the author) and holds new work of the keys and launchers whose starts called in as that account at 80% of the limit.
3. **CI capacity.** The CI adapter gains one method: how long jobs wait for a runner (from each job's queued and started times over the last 30 minutes, counting jobs still queued at their age so far). No new builder starts while that median is over 10 minutes; `held` says so. Adapters that can't tell answer "unknown", and today's behaviour applies. (No new permission: job times come with job results.)
4. **Collisions.** Claims on path globs get coarse when hundreds of agents share one repository.
   - Builders claim the files a task changes (as fix starts already do), not the issue's whole glob, once the task names files.
   - Hot files (claimed or changed by the most open pull requests) are listed with a split suggestion (stats), and tasks that touch only hot files wait behind larger ones (speed rules).
   - Finer claims (parts of a file) are "Later".
5. **Review capacity.** `review.parallel` (part 3 of "Mergepace runs the team") becomes 1 to 50 (default 2 unchanged); the dispatcher starts one reviewer per "most reviews per run" (usage design, default 5) pull requests waiting, within the setting.
6. **Enough work.** 1,000 agents need hundreds of ready tasks. The open-task limit per repository (tasks design, 1,000) becomes a setting, 1 to 10,000 (default 1,000). When ready tasks fall below the number of free slots, `held` says "Agents are waiting for tasks: [N] ready, [M] agents free", and the planner role (when on) is started to plan labelled issues.
7. **Limits per repository and organization.** "At most 100 waiting workers per repository" becomes a setting (1 to 10,000). "Starts a day" (`pace.daily_starts`, "Budget and limits") becomes 1 to 100,000. Each organization gets a fair share of a server copy's waits and dispatcher time, so one large organization can't starve others.
8. **Several server copies.** Required before 1,000 agents on one server: state in the database (#489), LISTEN/NOTIFY to wake waits, the dispatcher spread across copies by repository lock (already per repository).
9. **Cost and safety.** Organization usage budgets (usage design); a **stop-all** switch per organization and per repository (starts nothing, hands out nothing, tells running agents to stop at their next call). Anyone with write access can stop; only admins resume; both go in the audit log. Runaway-run alerts group by cause instead of one per run.

#### Limits per organization on a shared server (amendment, 2026-11-11)

Part of #986 (accepted, `launch`; owner, 2026-11-07, gap check for outside users). The hosted server is shared by many organizations; today only each key (120 calls a minute) and each repository (100 waiting worker slots) are capped, so one organization can crowd out the rest. Part 7's fair share of waits and dispatcher time stays; this adds caps on what one organization can add and send.

- **What is capped, per organization** (the code host owner, the projects design's organization level), with the default every server gets:

  | Cap | Default | Counted |
  |---|---|---|
  | Repositories | 500 | repositories with Mergepace on |
  | Agent access keys | 300 | worker and agent keys not cancelled |
  | Launchers | 50 | launchers at any level in the organization |
  | Waiting worker slots | 1,000 | across its repositories (each repository's 100 stays) |
  | API and connector calls | 1,500 a minute | across its keys and its signed-in people (each one's 120 stays) |

  The defaults are generous for one team (the 1,000-agent goal above fits in them), so most servers never touch them. Sign-ins, health checks, the code host's signed webhooks and pausing aren't counted (pausing counts only against the key's or person's own limit). A call or wait that can't be tied to an organization counts only against today's per-key limit.
- **Where they're set:** only by whoever runs the server, in the server's `.mergepace.yml` (the file of "The server's floor"), never on a screen and never at an organization, project or repository level:

  ```yaml
  org_limits:
    repositories: 500
    keys: 300
    launchers: 50
    waiting_slots: 1000
    calls_per_minute: 1500
    orgs:                 # optional, per organization, either way
      fabrikam: {repositories: 2000}
  ```

  Read with `KnownFields(true)` like the rest of the file: a misspelt name or a value that isn't a whole number from 1 to 1,000,000 stops the server with what to fix. A value that isn't set takes the default. No "no limit" value.
- **Nothing is taken away.** A cap only refuses adding more (a repository, a key, a launcher, a wait, a call). What an organization already has above a lowered cap keeps working, and its pages say so ("fabrikam has 620 repositories; this server allows 500, so no more can be added").
- **Refusals say what to do**, in plain words, naming the organization, never another organization's numbers:
  - repositories: "fabrikam already has 500 repositories on this server, the most it allows. Turn Mergepace off on one you no longer use, or ask whoever runs this server for more.";
  - keys: "fabrikam already has 300 agent keys, the most this server allows. Cancel keys you no longer use on Agents, then try again.";
  - launchers: the same shape, pointing to Agents › launchers;
  - waiting slots: `429` with `Retry-After: 60`, "fabrikam's agents already have 1,000 worker slots waiting, the most at once. Ask for work every minute instead, or try again later." (as today's per-repository answer; the worker already waits and retries);
  - calls: `429` with `Retry-After` and "Too many calls from fabrikam this minute. Wait a minute, then try again." (connector: a tool error saying the same). Nothing is read from the code host for a refused call.
- **Seen before it bites:** at 80% of a cap, Your repositories shows one line under the organization's heading (or at the top with one organization): "fabrikam uses 410 of 500 repositories this server allows." Whoever runs the server sees on each repository's Setup page the organizations at 80% or more of any cap except calls a minute (a rate per copy, not a stored count), worst first, at most 20 rows. Nothing else is shown.
- **Scalable and safe with server copies:**
  - repositories, keys and launchers are counted in the database in the same transaction that adds one, under a per-organization advisory lock, so two copies never both add the 500th;
  - waiting slots are counted where today's per-repository count is (`JoinWait`, the database with several copies);
  - calls per minute are counted in memory per server copy, like today's per-key limiter (bounded keys, evicting idle ones); with several copies each enforces the full cap, which docs/hosting.md says.
- **Not a loosening:** caps only refuse more; no merge rule, access check or safety check changes; no new permission or paid service.
- **Load test** (the simulator, nightly): one organization at its calls and waits caps with 1,000 agents next to a small one with 5 agents: the small one's `next_task` and `can_merge` answer times (95th percentile) stay within 20% of a run without the large one, and none of its calls is refused.
- **Tests** (fixed data, fake code host): each cap refuses at the cap and allows below; a per-organization override wins both ways; an unknown name or a 0 stops the server; two copies adding the 500th repository at once add one; a lowered cap keeps what exists and refuses more; one organization over its call cap doesn't refuse another's calls; refusals never name another organization; the 80% line appears at 400 of 500 and not at 399.
- **Docs:** docs/hosting.md lists the caps, their defaults and `org_limits:`; docs/guide/troubleshooting.md lists each refusal and what to do.
- **Build tasks**, one pull request each: (1) `org_limits:` read from the server's file, counts and refusals for repositories, keys and launchers; (2) waiting slots and calls per minute per organization; (3) the 80% lines and the list on Setup; (4) the simulator load test.

#### The simulator

- `internal/sim`: the real server and dispatcher against a fake code host (with its rate limits and secondary limits), fake CI (configurable run time, queue and failure rate, flaky tests included) and fake agents (configurable task time, review time, failure rate). No real API calls, no AI calls.
- Runs at 1, 10, 100, 1,000 and 5,000 agents over one or many repositories; reports merges an hour, time to merge, waits by cause, API calls an hour per installation, server CPU and memory, database queries.
- Runs nightly on a self-hosted runner (not on every pull request), and posts its numbers as a comment on the Roadmap. When merges an hour at 1,000 agents drop by more than 20% from the median of the last 7 nights, it opens a `bug` issue.
- Goal (checked by the simulator): with PR CI at 5 minutes and a merge queue, 1,000 agents on 50 repositories keep every repository at its merge ceiling with no wait over 30 minutes for a task, a review or a runner; one server copy holds 10,000 waits on the machine size the docs name.

#### Build order

1. The one-agent Setup row and "I'll approve"; the guide's one-agent page.
2. The simulator, at 1 to 100 agents first (it measures every step below).
3. The merge ceiling in the pace target and `held`.
4. Both code host budgets and their `held` lines (with #573).
5. Runner wait in the pace (CI adapter method).
6. Reviewers in proportion; higher limits as settings (waits, tasks, starts); fair share per organization; limits per organization on a shared server (amendment above, #986).
7. Merge-queue adapter (GitHub merge queue first, GitLab merge trains next).
8. Stop-all switch and grouped runaway alerts.
9. Simulator at 1,000 and 5,000 agents; several server copies (#489) before that run can pass.

### A ready-made team (amendment, 2026-11-07)

Owner request (owner, 2026-11-07): "All those scheduled tasks … would be good for other users. How can we add them to Mergepace so users can use or add them easily without much setup?", then "not just the ones we added now but all of them", "all of them, and think if we are missing something", and "a base team setup would be nice to provide them in a click". Earlier the same day, for his own repository: "If it improves the system and user experience it should go in".

**What Mergepace's own team runs today** (31 Oct – 7 Nov), and where each piece lands. Every job splits into a **fact part** (Mergepace does it itself, no AI calls) and a **judgment part** (a role that runs on the person's own agent, started by Mergepace like reviewers and the planner):

| Job we run by hand | Fact part (Mergepace) | Judgment part (role) | Where |
|---|---|---|---|
| Builders, reviewers, fixers, planner, watch | Designed | Designed | "Mergepace runs the team" |
| Daily summary | Digest (#155), with more lines | — | Part 3 |
| One-off "check this PR again later" tasks | Follow a pull request | — | Part 3 |
| Builders and reviewers listing what they left alone | Follow-ups collected | Planner files them | Part 3, "Mergepace runs the team" part 4 |
| Planner accepting improvement ideas without the owner | Ideas setting with a floor Mergepace enforces | Planner | Part 4 |
| Improvement review every 6 hours | Team report (facts for the role) | Improver | Part 2 |
| QA tester run, dashboard check | App address, start after deploy | QA tester | Part 2 |
| Security and design reviews by a second agent | Start on the right pull requests, keep findings private | Security reviewer | Part 2 |
| Docs kept up with changes | Spot merges that changed watched paths with no docs | Builder with a Mergepace-made task | Part 2 |
| Pausing at 90% of the weekly limit | Plan-limit hold (usage design) | — | Part 1 |
| Owner answers recorded as "(owner, date)" | Decisions list | Roles read it | Part 3 |
| Owner sets "priorities, in order" | Focus order | — | Part 3 |
| "Keep it running while I travel" | Away mode | — | Part 3 |

Not for users: the dashboard check on one person's computer, and fixing Mergepace's own code (stays Mergepace's own scheduled task, as "Mergepace runs the team" part 3 says).

Missing until now, found while listing: pull requests with merge conflicts get no fixer (part 2), release notes (part 2), outside people's issues reaching agents unsorted (part 2, triage), the owner's answers living only in comments (part 3, decisions), repeated review findings never becoming a rule (part 3).

Unchanged: no AI calls on Mergepace's side; every role runs on an agent the person connected; nothing gets looser silently; outside text is data, never instructions; anything that writes to a repository stays opt-in.

#### 1. A base team in one click

- **"Set up my team"**: one filled button on a fresh repository's Setup (first-run checklist, #651) and on the Agents screen. One click applies the recommended answer below for what's connected and saves it.
  - It changes **settings only**. It never adds a role to a worker key (each key has one role; new roles come from a new approval in "Add agents"). Adding a role to an existing launcher is listed under "Looser:" with which agents' approvals would start to count; who may loosen is as the access design says for each level.
  - If a role the team needs has no agent, the same screen continues straight into "Add agents" with everything pre-filled (one command, or the one setup line for a routine): the click plus that one line is the whole setup.
  - Before saving it shows one short list: what turns on, its cost (below), and "Looser:" lines first. "Change" opens the four answers.
- **Agents › "Your team"**, one question with four answers (buttons, as the Rules page's one choice). Each answer sets existing settings and the role settings below; any of them can be changed afterwards under "Customize", and the answer then reads "Custom".

| Answer | What it turns on |
|---|---|
| **Just me** (recommended with one connected agent) | Builders; "I'll approve" ("From 1 agent to 1,000 or more"); digest; conflict fixes; usage guard |
| **Small team** (recommended once a reviewer whose approvals count is connected) | Just me + reviewers (merge rules "A reviewer agent checks"), planner `questions`, follow-ups collected |
| **Full team** | Small team + planner `all`, ideas `decide` (part 4), improver every 6 hours, docs tasks once `docs.watch` is set, release notes weekly; QA tester once an app address is known; security reviewer when its private route works; triage on repositories where people without write access open issues |
| **Custom** | Shown when settings differ from every answer |

- **"Looser:" lines are computed** from the difference between the current settings and the answer, never assumed from the answer's size (turning off the security reviewer, for example, is listed).
- **Alerts** in every answer go through the digest webhook (#155) and notifiers once built. The status issue writes to the repository, so it stays the `.mergepace.yml` opt-in (UI design, "When you're away"), offered as a Setup row, never turned on by this click.
- **Usage guard**, in every answer: the usage design's "Plan limit seen" hold, with its percent set to 90 instead of 95 (stricter). It holds all starts and hand-outs in the repository until that window resets, finishing work included, as the usage design says. It only works when the agents report plan windows; when none have in 7 days, "Your team" says "Usage guard: your agent doesn't report its plan usage" and offers the start budget (`pace.daily_starts`) instead, with the current value preselected and 10, 25, 50, 100 to pick; a higher pick is listed under "Looser:". A person may change either; turning the guard off is listed under "Looser:".
- **Cost before saving:** starts a day per role (from the role's daily limit), and once the usage design has a week of numbers, usage a day per role in its weighted units, shown against the repository's usage budget when one is set ("about 6% of your budget"); before that, "Measured after the first week". Mergepace never claims to know a plan's size.
- A role with no agent shows on the agent plan ("What this repository needs") with "Add", not as an error.
- Same choice at organization and project level, inherited like other settings.

#### 1a. Team v1: the launch version of part 1 (amendment, 2026-11-15)

Owner decision (owner, 2026-11-15): new users get a ready team in one click on day one, and "reduce to a minimum manually created agents and tasks for users; it should all be automated". Part 1 waits on roles and holds that don't ship by 30 Nov, so launch ships this smaller version of it. Everything in part 1 not changed here still holds.

- **Same button and screen:** "Set up my team" on a fresh repository's Setup and on Agents, and Agents › "Your team" with the answers **Just me**, **Small team**, **Full team** and **Custom**.
- **What each answer turns on at launch** (only what launch ships):

| Answer | What it turns on |
|---|---|
| **Just me** | Builders; "I'll approve" ("From 1 agent to 1,000 or more") |
| **Small team** (recommended once a reviewer whose approvals count can serve the repository) | Just me without "I'll approve" + reviewers (merge rules "A reviewer agent checks"), planner `questions` |
| **Full team** | Small team + planner `all` and the improver (`every_6h`) |
| **Custom** | Shown when settings differ from every answer |

- **Setup leads with one routine for all roles** (one model): the setup line once, for a routine that serves every role the answer needs (builder, reviewer, and planner and improver when on). Per-tier routines, workers, CI and webhooks are folded under "Other ways". With a reviewer start's own approval key (#2375), that one routine's reviewer counts as a reviewer whose approvals count ("Keys and roles", unchanged), so Small team is the recommended answer as soon as that routine is connected. With `review.other_person` on, a solo owner's routine still runs every role as the same person, so its approvals never count there (part 1 of "Mergepace runs the team"); "Your team" then still recommends Small team when nobody but the owner can approve (the owner can't approve the agents' pull requests), and says in one line to add a reviewer agent that runs as another account; when other people can approve, it recommends Just me and says why in one line (PR #2779).
- **Hidden at launch** (they come back with their build steps, unchanged): the usage guard (needs the usage design's plan holds, #309), ideas `decide` (#863, unless it ships before launch), digest, follow-ups collected, conflict fixes, docs tasks, release notes, QA tester, security reviewer and triage. "Your team" doesn't name them; an answer never turns on something that isn't built.
- **Cost before saving:** starts a day per role from its daily limit; usage reads "Measured after the first week" until the usage design has numbers.
- **Kept from part 1:** settings only (adding a role to an existing launcher is listed under "Looser:" with whose approvals would start to count; a worker key never gains a role); "Looser:" lines computed from the difference between the current settings and the answer, never assumed; the status issue is never turned on by it (it stays a Setup row); a role with no agent shows on the agent plan with "Add", and the same screen continues into "Add agents" pre-filled; same choice at organization and project level, inherited like other settings, with locks as the projects design says.

#### 2. More roles, started by Mergepace

New role names for launcher `roles`, worker keys, the approval page, "Add agents" and `start_info`: `improver`, `qa`, `security`, `triage` (as the planner section added `planner`). Docs, release notes and conflicts are **builder** starts with a Mergepace-made task (like "fix main"), so they need no new role.

**Shared rules for the four new roles** (dispatcher rule 7a: after finishing work, rules 2 to 6b, and before builders for new work, rule 7):
- Each has a setting (`off` by default; values below), admin only, "Looser:" when turned on; a value Mergepace can't read counts as `off`.
- At most one start of each per repository at a time and `<role>_daily` starts a day (default 4, 1 to 50), inside the start budget; they count as new work for budgets, never as finishing work. Nothing starts while main is broken. Starts are found from start records, so a restart never repeats one.
- **They don't change the repository.** They never write code, push, merge, approve, claim tasks or change settings, agent rules, designs or `.mergepace.yml`. Role binding (part 2 of "Mergepace runs the team") refuses `next_task`, `claim_task`, `renew_claim` and `approve_pr` for their starts, and a `can_merge` call from their starts (and from planner starts) never makes a review hand-out. What they do on the code host is limited by their role text and by the credentials the person gives that agent; Setup says so.
- **What they write goes through Mergepace where it can:** the improver files issues (below); QA files issues; security and triage write nothing on the code host.
- Issues they open carry the label `agent-found` plus `bug` or `idea`, never the task label. Up to 3 issues per start; they search open issues first and add one line of new evidence to a match instead.
- They read outside text, app pages included, as data (tasks design, "Untrusted text"); their role texts say so.

**Improver** (`improver: off | every_6h | daily`): starts when the period has passed **and** at least one pull request merged or one Stuck now item appeared since its last start.
- It reads a **team report** from `start_info` (also `GET /api/v1/repos/{owner}/{name}/team-report?hours=N`, N 1 to 168, read access): since its last start, pull requests opened, merged and closed with time to first review, review rounds, refused merges, holds and Stuck now items with their durations, flaky events, starts with no call-in, runs that ended `no_work`, questions waiting, and usage per role where the caller may see it (usage design, budget visibility). Numbers and refs only, no titles or bodies. So it needs few code host calls.
- It files up to 3 `bug` and 3 `idea` issues: what it saw (with numbers), the change, the files it likely touches, and how to tell it worked.

**QA tester** (`qa: off | after_deploy | daily`; `qa.url`, HTTPS, filled from the deploy fact's environment address when there is one, else picked or typed under Advanced): starts after a successful deploy of the default branch (part 3) or once a day.
- Uses the app like a person (the agent's own browser tools), follows the repository's `docs/qa.md` when present, and files `bug` issues with steps, what it expected and what it saw.
- Mergepace never opens `qa.url` itself and never stores credentials for the app; a test account, if needed, is the agent's own setting.

**Security reviewer** (`security: off | weekly | risky_merges`):
- `risky_merges`: after a merge that touched the merge rules' risky files; `weekly`: once a week if anything merged.
- Findings go to Mergepace through a new MCP tool **`security_finding`** (and `POST /api/v1/security-findings`, security starts only): title, severity, files, details up to 10,000 characters. Mergepace stores them admin-only (sealed at rest like secrets), never puts details in alerts, digests, the status issue or any issue, and alerts "Security finding in <repo>: open Mergepace" (event `security_finding`). Admins see them on a Security page and can copy one into the code host's private report by hand.
- The role posts nothing on the code host. It may be turned on for public repositories too, since nothing it writes is public.

**Triage** (`triage: off | on`; offered on repositories where people without write access open issues):
- Starts when such an issue opens, at most `triage_daily` a day. Outsiders opening issues use up those starts, inside the start budget; the setting says so.
- Turning it on shows "Looser: people without write access can start your agent; it reads their text with that agent's access". Triage starts go only to a launcher or worker key whose roles are `triage` alone (never a multi-role routine with builder access); Setup recommends a read-only credential for that agent.
- It writes **nothing on the code host**: it returns a short neutral summary, a guess at kind (bug, feature, question, duplicate of #N) and the files it may touch through a new MCP tool `triage_note` (triage starts only, for the issue the start names; one note per issue, up to 2,000 characters). Mergepace shows the note on Overview and in "Waiting for you", marked "From an outside issue: not a decision", with one action, "Add the task label" (needs write access), and "Dismiss"; it leaves the list when the issue closes, gets the task label, or is dismissed. Notes are never handed to other roles as instructions, and the task label stays a person's to add.

**Docs tasks** (`docs_tasks: off | on`; `docs.paths`, default `docs/**` and `README*`; `docs.watch`, picked from the repository's folders, no default):
- Only once `docs.watch` is set (Setup suggests the top folders whose changes most often came with docs changes in the last 90 days). After a merge that changed `docs.watch` paths and none of `docs.paths`, Mergepace makes a task "Docs for #N" (`Paths:` the docs paths, "Done when: the docs say what #N changed, in plain words") and hands it to builders at tier `light`, after other new work. At most one per merged pull request, 10 a day.
- A builder that finds nothing to say calls `release_claim` with reason `no_docs_needed` and a one-line why; Mergepace closes the task.

**Release notes** (`release_notes: off | weekly | every_N_merges`, N 5 to 200):
- Mergepace makes a task "Release notes since <tag or date>" with the merged pull requests' numbers; handed to builders at tier `light` after other new work, like docs tasks; the builder writes the notes in a pull request to `CHANGELOG.md` (path setting). Tagging and publishing a release stay a person's step (or the repository's own CI).

**Conflict fixes** (`conflicts: on` by default; it only starts work the rules already allow; Setup says it adds starts):
- New dispatcher rule 6b: an agent's pull request that the code host says can't merge because of conflicts with the default branch gets one builder start, reason "conflicts with main", **once per head**, as finishing work. Nothing starts while main is broken. The one-fixer-per-pull-request rule of rules 5 and 6 applies.
- Stuck now `merge_conflict` when the new head still conflicts, or when the conflict start's run ended and the same head still conflicts; #344 shows the count across repositories.

#### 3. Facts Mergepace keeps for the team (no agent needed)

**Digest** (#155, amended): adds "Improvements: N ideas, N accepted, N not taken" (with the best two), the usage guard's state, "Deploy: main is live / not deployed for 2 h", questions waiting, and the number of new security findings (never their details). Daily by default when any team answer is picked; a weekly one (Mondays) optional.

**Notifications** (new, on the web): a person's own list ("bell") on every page, with alerts, followed pull requests and security finding notices. Security notices go to the repository's admins; other alerts to signed-in people with write access who have seen the repository in the last 30 days; followed pull requests to their followers. At most 500 per person, kept 30 days. The digest webhook and notifiers (once built) carry the same items. This is where everything below is delivered.

**Follow a pull request** ("Follow" on a pull request row; MCP `follow_pr` from a person's own connector session, refused for role starts):
- Mergepace adds one notification on each change: merged, closed, changes asked, CI red, a Stuck now item for it. Ends at merge or close, or after 7 days. At most 50 per person.
- Replaces scheduled "check again in 20 minutes" runs.

**Follow-ups collected:**
- Mergepace reads "Follow-ups (not blocking)" sections from verdict comments (the lines it already reads, from accounts with write access) and from the pull request body (agents post with the person's account, so other comments can't be told apart). Each item becomes one row (repository, pull request, text up to 300 characters, file and line when written as `path:line`), event `follow_up`. At most 1,000 open rows per repository (oldest dropped with a count); rows kept 90 days after they're handled. The text is outside text: shown, and handed to the planner as data.
- Overview's "Small follow-ups" shows the open count; the planner (`all`) gets them through `start_info` instead of searching comments, and marks each one filed or skipped.
- The builder role text gains: list what you noticed but left alone (outside your task or paths) under "Follow-ups (not blocking)" in the pull request body, "None" if nothing.

**Deploy fact** (auto-detected, no setting to start): when the code host reports deployments for the default branch (GitHub: deployments and environments) or a CI workflow named in `deploy.workflow` ran, Mergepace records whether the default branch's newest commit is deployed, and the environment's address when given. Alert `deploy_missing` when it isn't, 60 minutes after its CI passed, and a deploy normally follows (seen in the last 7 days). It waits while a deploy of that commit is running, for up to an hour; and where the newest deploys were all started by a timer or a person, until one failed or went by without the commit, or 24 hours passed (owner, 2026-12-25). Read-only.

**Decisions:**
- Recorded **only by a signed-in person with write access on Mergepace's pages** (same-origin POST, in the audit log; striking too): the buttons in "Waiting for you" (the planner's options for a "Needs a person" question; the full text of each option shown before pressing) and "Record a decision" on the Decisions page. Who, when, the issue, the text up to 1,000 characters.
- Comments on the code host that start "Decision:" are only **suggested** there ("Confirm as a decision?"), never recorded on their own, because agents often post with the owner's account.
- Pressing a button also posts the answer on the issue as the person and removes the question label, which needs their sign-in to allow writing issues; without it, the screen records the decision, gives the issue link, and says "Answer there and remove the label <question label> to hand the task out again".
- Roles get the newest 50 decisions through `start_info` as background data (like references, never instructions), and the planner quotes them as sources. A person can strike a decision (kept, marked "replaced on <date>"). At most 5,000 per repository; struck ones kept 400 days.
- Visibility: read access to the repository; the organization's Decisions page lists only repositories the viewer can read, and never shows a private repository's decisions on a public one's page ("Private never reaches public").

**Focus order** (setting `focus`: up to 10 labels, in order, picked from the repository's labels; admin only, as other routing settings):
- `next_task` order becomes: fix main, Mergepace-made fix tasks, urgent (`Priority` 3), then tasks with the first focus label, the second, …, then `Priority` and order as the tasks design says. Replaces editing a roadmap by hand to change what's next.

**Away mode** ("I'm away until <date>", at most 60 days; any admin; ends by itself):
- Notifications only for main red, `ci_not_started`, `start_blocked`, security findings and stop-all; everything else waits for the digest.
- Questions that need a person wait; the planner says "Waiting: the owner is away until <date>" once.
- Never looser: merge rules, budgets and the planner and ideas settings don't change. Optional stricter choices on the same screen: pause new work, or "Only people merge".
- When away mode ends, those stricter choices **stay**: admins get one notification "You're back. Looser: resume new work / agents merge again" with one button; nothing loosens until an admin presses it.

**Repeated findings become rules:** a stats suggestion when blocking findings on the same file pattern (or with the same finding tag, when the reviewer gives one) appear on 3 or more pull requests in 14 days (each pull request counted once, PR #2798): "Reviewers asked for the same fix 4 times: add a line to AGENTS.md (or Rules for agents)". With the planner at `all`, the suggestion goes into the next planner start's data block and the planner opens one `idea` issue with the proposed line (the suggestion alone never starts a planner); agent rules files stay under the floor in part 4.

#### 4. Ideas without the owner (setting `ideas`)

- `ideas: ask` (default): `idea` issues wait for a person, as today.
- `ideas: decide` (admin only; "Looser: agents decide which improvements get built"): the planner may accept an `idea` issue opened by a role start or by an account with write access when it makes the team faster, cheaper or more reliable, or Mergepace simpler for people, and fits the repository's AGENTS.md or CLAUDE.md. It then writes the build tasks with the task label. When the idea changes a document under `design.paths` (default `docs/design/**`), one of those tasks is the design change itself (`Paths:` that document), built by a builder and reviewed like any other; the planner still never writes files.
- **The floor, enforced by Mergepace, not only by the planner:** with `ideas: decide` on, `next_task` doesn't hand out a task whose `Paths:` line is missing or can't be read, or has any glob that could match agent rules files (`AGENTS.md`, `CLAUDE.md` in any folder), `.mergepace.yml` or CI files (for example `**`), until a signed-in person with write access presses "Allow" on it (`task_held` reason `needs_person`, listed in "Waiting for you"). The planner's role text adds: an idea that would loosen a merge rule, an access or safety check or a budget, spend money, or need a permission or setting only a person can change gets "Needs a person". Ideas from accounts without write access are never accepted by an agent.
- The planner comments "Accepted:" or "Not taken:" with one line why, and the digest counts both.
- Planner starts for ideas: when an `idea` issue is opened by an account with write access, or the `idea` label is added by one (with `ideas: decide` and planner `all`), within `planner_daily`.

#### Screens

- Agents: "Set up my team" and "Your team" (part 1) above "What this repository needs"; each role with its cost and a link to its settings.
- Overview: "Small follow-ups" count; "Waiting for you" with decision buttons, triage notes and held `needs_person` tasks; the away banner.
- The notifications list on every page; "Follow" on pull request rows.
- Rules › "How work is handed out": focus order; planner and ideas settings with their "Looser:" lines; role settings folded under "More roles".
- Decisions and Security (admins) pages under the repository; Decisions also under the organization.

#### Build order (each with tests and docs; role-based steps after "Mergepace runs the team" steps 2 and 6)

1. Follow-ups collected (events, rows, builder role text line, `start_info` for the planner).
2. Conflict fixes (rule 6b, `merge_conflict`).
3. Focus order.
4. Notifications list; follow a pull request.
5. Decisions list, decision buttons in "Waiting for you", decisions in `start_info`.
6. Deploy fact and `deploy_missing`; digest additions (#155).
7. Away mode.
8. Rule 7a and the shared rules for new roles; the team report; the improver.
9. Ideas setting, the `needs_person` hold, planner idea starts.
10. Docs tasks and release-notes tasks.
11. QA tester.
12. Security reviewer (`security_finding`, the Security page).
13. Triage (`triage_note`).
14. Repeated findings suggestion.
15. "Set up my team" and "Your team" with costs and the usage guard (after the usage design's plan holds and budgets, U12).
    - Before launch: Team v1 (part 1a) first; this step then adds the usage guard and the other answers' items as their steps ship.

### A red main stops merges, not work (amendment, 2026-11-26, #3939)

Main went red 5 times in the 24 hours to 23 Nov, and again on 26 Nov; each time every start but the fixer waited until the fix merged. One flaky test stopped the whole team. This amendment replaces the "Main is broken" stop condition (When Mergepace starts an agent, item 1) and the last sentence of Build order item 4.

- **Work goes on.** While main is broken, `next_task` and `claim_task` answer as on a green main, except that the "fix main" task goes first while nobody holds it. The dispatcher still starts the fixer first; builders and reviewers then start by the usual rules. The pace target doesn't grow while main is red (it stays where it was, as today).
- **Merges wait, as today.** can_merge and Mergepace's own merges refuse every pull request but the fix-main one while main is broken. Once main is green, the fresh-base rule re-tests held pull requests before they merge. Nothing about merging gets looser.
- **Main's failure isn't the pull request's.** When every failing test of a pull request's CI run also fails on main's current red run (same test name, in any of main's failing jobs: CI may split pull requests and main into differently named jobs; amendment 2026-12-04, #5762), the pull request's failure doesn't count as its own: no "failing CI" builder is started for it, and it shows "Waits for main to be fixed". If either run's failing tests can't be read, the failure counts as the pull request's own, as today.
- **Screens.** Where Today and `repo_status` say main is broken, they say merges wait for the fix, not that work stops (no "only a fixer is started").

### Merge train when the code host has no queue (amendment, 2026-12-05, #5866)

GitHub's merge queue needs Enterprise Cloud on private repositories, so on most private repositories slow CI meant one merge per CI run and a pile of waiting pull requests (5 Dec: 30 open agent pull requests, 8.9 hours median to merge). Owner decision (owner, 2026-12-05): Mergepace batches merges itself when the code host's queue isn't on. This replaces "Mergepace doesn't build its own queue" (From 1 agent to 1,000 or more, step 1) and the matching sentence of docs/design.md.

- **When.** Setting `merge.train` (repository and above): `auto` (default) or `off`. With `auto`, a train runs only while the code host's queue (#723) is off for the repository and at least 2 pull requests are ready (allowed by the merge rules on their exact heads, own CI green, approved as the rules ask). With the host's queue on, nothing changes. `merge.train_size` (default 6, 2 to 20) caps a train.
- **Building a train (events first).** On a ready event, Mergepace makes branch `mergepace/train/<n>` from main's head and merges into it up to `merge.train_size` ready pull requests, in the order #4632 ranks them (else oldest ready first). A pull request that conflicts with the train is left out and gets a fix start ("conflicts with #N in the train"). One train at a time per repository, plus its halves while it splits.
- **First train after a stop (amendment, 2026-12-24, #932).** When merging starts again (the stop after a bad merge ended by itself, a person pressed Resume merging, or another hold that checks its pull requests again was lifted), Mergepace first checks the waiting pull requests again, then builds one train from all that are ready, up to `merge.train_size` (owner, 2026-12-24). Before, the train left with the first 2 checked and the rest waited for it to land.
  - The train is built when `merge.train_size` are ready or the last of those checks finishes, whichever comes first: an event, not a timer. If a check never finishes, it is built 1 minute after the last one was due, with what is ready, so merging never waits without end, also after a restart or on another server copy.
  - Meanwhile a pull request that could merge alone waits too, as while a train is being built. The fix for main never waits. If only one is ready, it merges on its own.
  - The held line and `repo_status`'s `train` line say that Mergepace is checking the pull requests for one train.
  - At any other time 2 ready pull requests make a train at once, as above. No merge rule changes.
- **CI on trains.** The repository's CI must run on pushes to `mergepace/train/**`. Setup checks it (the same row as the `merge_group` check); until it passes, the train stays off and Setup says why, with the lines to add.
- **Green train.** Mergepace merges the pull requests one by one with the repository's merge method, in train order, then checks that main's tree equals the train's tree. If main moved by something else in between, it stops and builds a new train from the pull requests left. Pull requests in a train get no branch updates (#5116's one-at-a-time catch-up applies only outside a train). The tested tree is the merged tree, so the deploy and the stop after a bad merge work as today.
- **Red train.** The train splits in halves and each half is tested as its own train, down to single pull requests. A pull request that fails alone leaves the train with a fix start ("failed in train: <check>"); the rest go on. A single pull request whose failing check passes on one retry counts as flaky (Flaky tests don't stop the team), not as its own failure.
- **Nothing gets looser.** A train holds only pull requests the merge rules allow on their exact heads; a red or unfinished train merges nothing; a change request, a new push or a lost approval takes a pull request out and rebuilds the train; the stop after a bad merge and a red main stop trains too. Train branches are deleted when their train ends.
- **Where it lives.** A `train` kind on the merge-queue interface (`Area: merge`, shared integrations base), so any code host without a queue gets it. The host calls it needs (create a branch, merge a head into a branch, compare trees, delete a branch) go through the host adapter. No new App permission: Contents: write, as for branch updates.
- **Limits, said on Setup.** The code host's "branches must be up to date before merging" rule makes every merge after the first need a new run: while it's on, the train stays off and Setup says so.
- **Pace.** With trains on, the merge ceiling is train size × 60 ÷ median train CI minutes (stats and the open pull request limit, #5865, read it).
- **Screens.** Today: one line per train, "Train: #1431, #1432, #1433 testing (4 min)"; a pull request's card says "In train" with the train's link. Rules › Merging: the `merge.train` switch and size. Report: CI runs saved by trains (pull requests merged by trains minus train runs).
- **Build order** (each with tests and docs): 1. the `train` kind and building a train branch (strong); 2. Setup's check for CI on train branches; 3. the green path; 4. the red path with halving and the flaky retry (strong); 5. Today, Rules and Report lines.

### Merge planner: one order, and more than one train (amendment, 2026-12-25)

Owner request (owner, 2026-12-25): the best way to order and merge pull requests for long term and growth. Approved the same day, including the one looser rule below. It wins over the merge train section above where they differ. The merge rules stay the only thing that says what may merge.

**Why.** Agents open pull requests faster than one train at a time lands them. A pull request could also lose its place in line, one flaky test could stop a whole repository, and a train with one bad pull request in 6 could take 8 test runs in a row.

- **One order for everything.** Trains, one-by-one updates and the check after a stop use one shared function, first to last:
  1. the fix for a red main;
  2. security fixes: the claimed task carries the `security` label, set by someone with write access;
  3. pull requests past the merge wait (`target_merge_hours`, 60 minutes when unset), longest first;
  4. the one that unblocks the most tasks, whole `After:` chains counted;
  5. the one that has waited longest;
  6. the lowest number.

  Reviewer agents are started in the same order, but keep their own rule that pull requests sharing files, or with changes asked, go oldest first. Security changes the place in line, never the checks.
- **Waiting time is kept.** It counts from when the pull request was first ready, and is saved. A train that ends, a restart, an update with main or a new push doesn't reset it. Changes asked on it, or its own tests failing, do.
- **A flaky failure on main doesn't stop merging (looser, approved by the owner).** With `until_green`, when the commit that failed on main is the one that passes on a re-run, merging starts again at once instead of after 30 minutes. A pass on another commit, a second red commit since the stop, or anything Mergepace can't read keeps the 30 minutes. `until_person` still waits for a person.
- **A train's flaky failure is run again once, before any split,** when every failed job is a known flaky test, or ended without naming a failed test and its machine was lost. Any other failure goes on to the next step at once.
- **Likely culprit first.** When exactly one pull request in a red train changes the file of a failed test, or else its folder, the others are tested together first and that one alone after them. With none, or several, the train splits in halves as before. The guess only picks what is tested first: a pull request is blamed only when it fails alone, twice.
- **A second train on top of the first.** It is built on the first train's result, so it tests what main will be. It starts only when 2 or more ready pull requests wait, no test job is queued and the first train isn't being split. It merges only after the first merged in full and main holds exactly those files. If the first fails or loses a pull request, the second ends, its tests are stopped and its pull requests keep their place. Setting `merge.trains_at_once`: `auto` (at most 2), or 1 to 4; more is looser on test machines only, never on rules.
- **One CI start per train.** The code host sees one push per train that starts CI, whatever its size, also where CI runs on every branch and when the last pull request conflicts.
- **Screens.** Work shows the merge line: each train with the minutes left, then what comes next, each pull request with its reason in a few words ("security fix", "waited 72 min, past the 60 min limit", "5 tasks wait for it"). `repo_status` says the same. A train that merges nothing always says why.
- **Later, only if merging is still the limit:** the train size follows the repository (one more after a green train while a backlog waits, half after a red one), pull requests that are likely to fail go last or alone (plain counts from the repository's own history, never a model), and folders that keep breaking each other are suggested for the list of #920. These go through the learning design (`../learning/README.md`).

**What tells us it works** (Report, before and after): time from ready to merged (median and slowest 10%), test runs per merged pull request, minutes merging was stopped by a failure that wasn't real, and green trains that merged nothing.

**Build order:** 1. numbers; 2. one order and kept waiting time; 3. the flaky failure on main; 4. one CI start per train; 5. the re-run and the likely culprit; 6. the second train; 7. the merge line. Each is useful alone.

## Out of scope (v1)

- Creating scheduled tasks or API tokens automatically. Claude.ai only allows that on the web, so it stays a one-time paste. (Amended 2026-11-03: the worker and the start event avoid the paste; see "Fewer steps to start agents".)
- Stopping a run that is in progress. Runs stop themselves through the loop rules above.
- Cost accounting in dollars. Starts and runs are counted, not money. (Amended 2026-10-31: usage in tokens, and an agent's own cost estimate when it reports one, are measured and budgeted as in [`../usage/README.md`](../usage/README.md). Mergepace still never prices tokens itself.)

## Build order

1. Storage and API for launchers (encrypted secrets, admin only, audit log), and start records with their start IDs.
2. The dispatcher with the stop conditions and the builder and reviewer rules, plus tests with a fake launcher.
3. The Claude Code fire client and the webhook client (URL checks, HMAC signing).
4. `next_task` reasons (no free task, pace target reached, main broken), and a "fix main" task: made by Mergepace while main is red, handed out before anything else, and closed when main is green again. Today `next_task` only answers `wait` while main is red (route.go paceCheck); amended 2026-11-26: tasks are handed out while main is red, see "A red main stops merges, not work".
5. The Agents screen's "Let Mergepace start it", Setup's row, and the budget display.
6. Builder and reviewer prompt templates ("Write the two tasks") updated for the loop and for acting on fire text only as a hint.

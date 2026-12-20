# Trust and control (design, 2026-11-07)

> **Amended 2026-11-20** (owner; docs/design/ui, "Layout (amendment, 2026-11-20)"): §1's modes read "Agents take tasks and merge" (Full), "Agents take tasks, people merge" (Hand out work) and "Watch only"; their stricter order and "Looser:" asks are unchanged ("Only people merge" is a merge rule, not a mode). Pause is **Pause everything…** and says what it stops (merging too; running agents stop at their next step); §4's until choices stay (I resume it, 1 hour, tonight, tomorrow morning, a date), defaulting to "I resume it" (no until: it waits for a person). A new repository still starts on Watch only (Set up's last step), and Resume lists what will merge and start. §5's Stop using lives in **Rules › More**. Every saved change records who, when and before → after (Recent changes; Since you were last here).

Owner request (2026-11-07): "do a deep review if anything else is missing", then "file all + design fixes". Three independent reviews (daily use and recovery; agents and integrations; trust and control) looked at main f335e80 as a careful tech lead trying Mergepace on a real repository. The building blocks are there, but a newcomer can't try it without risk, can't undo what it did, can't stop everything with one switch, and can be locked out of their own repository if Mergepace goes away. This design closes those gaps. It follows AGENTS.md: nothing gets looser silently, outside text is data, no AI calls on Mergepace's side, fewest steps, agnostic (vendor details stay in adapters).

Every setting below has a default that is the same as today or stricter; where a person turns one looser, "Looser:" comes first. Repository-facing settings live at every level (projects design: server › organization › project › repository, nearest wins, locks); server-only ones say so. Each new setting joins the projects design's level table with its stricter direction: `mode` (Watch only › Hand out work › Full, stricter first), `merge.max_per_hour` (lower is stricter), `merge.stop_after_break` (`until_person` › `until_green` › `off`), `merge.auto_revert` (off is stricter: it writes), "Needs no tests" (fewer patterns is stricter). Every screen follows docs/design/ui "Setup in the fewest steps, and the same everywhere".

## 1. Watch only: try it with nothing at risk

A **mode** per repository (and per project, inherited): **Watch only** · **Hand out work** · **Full** (today's behaviour).

- **Watch only:** Mergepace reads everything, decides everything, and **acts on nothing**: no merges, no agent starts, no hand-outs (`next_task` answers `wait` with the reason `watch_only`), and the check run it posts is neutral ("Mergepace is watching: it would allow / hold this change"), never blocking; since hosts count a neutral check as passing, the Require screen says "Mergepace is only watching: this check won't hold merges until you turn it on" while in Watch only; switching to Watch only while the host requires Mergepace's check is refused with "Turn off the required check first, or people can't merge" and a link. It records each decision it would have made as an event marked "would have": "Would have merged #12 (rule: small changes, tests pass)", "Would have started a reviewer for #14", "Would have given #31 to a builder".
- **Hand out work:** tasks are handed out and claims kept; agents are started; Mergepace still merges nothing (merging stays with people). The check run works as in Full (it reports and, if required, gates people's merges). Agents don't merge either: `can_merge` answers "no: people merge in this mode", the builder role text says not to merge, Mergepace's own merge is off, and a merge of an agent pull request by an agent's account is flagged in the audit log and as an alert. This is the step between watching and full.
- **Report › "What Mergepace would have done"** (in Watch only, and the last 7 days after switching): each decision with what actually happened ("Would have merged #12 at 14:02; a person merged it at 16:40", "Would have held #15: tests failing; a person merged it anyway and main broke"). Totals at the top: merges it would have made, how many matched what people did, time saved.
- **Default for a new repository: Watch only** in the first run (docs/design/ui, section 1), with one filled button after 24 hours of data or on demand: "Turn on: hand out work" / "Turn on: full". Changing the mode is an admin action; going from Watch only to anything else shows "Looser:" lines (what Mergepace will now do). Existing repositories keep Full. This adds one step for a new repository (the later "Turn on"); docs/design/ui "Setup in the fewest steps" lists it as the one step kept on purpose, for trust.
- **Replay** (built) stays the look back at history; Watch only is the look forward.

## 2. Undo

- **"Undo this merge"** on every merge Mergepace made (Overview, the PR's "why" page, the notification): opens a revert pull request on the host through the code host adapter (revert of exactly that merge commit), labelled `mergepace-revert`, with "Undoes #N, merged by Mergepace at <time> under rule <name>" in its body. It goes through the merge rules like any change (a revert of a risky file still needs what risky files need). Admins and write-access people may press it. It is an explicit person action, like pressing Merge: the revert pull request is opened with the App's access and records who pressed it. Mergepace writes no code of its own: a revert is the host's revert of an existing commit. This amends docs/design/ui "Files on GitHub" ("Mergepace never writes code") to "… except reverts a person asked for, and the opt-in auto-revert". The `mergepace-revert` label is used only where labels are switched on (the one `.mergepace.yml` change, ui design section 1); otherwise the body line alone marks it.
- **Undo after main breaks (opt-in):** `merge.auto_revert: true` in `.mergepace.yml`. When main's tests fail on a merge commit Mergepace made, and the same tests passed on the commit before it, Mergepace opens the revert pull request by itself within one minute, notifies, and gives the fix task to the agent that made the change ("Fix #N: it broke main"). Only for merges Mergepace made, only for the newest such merge, never twice for the same commit, never when a person merged anything after it. Off by default (writes to the repository).
- Settings already have "Restore the previous version" (ui design); everything else Mergepace changes (pauses, modes, budgets) shows its previous value and "Change back" in the audit log (section 6).

## 3. A brake on merging

New settings, all on by default with values that don't slow a healthy team:

- **No merging while main is red.** While any run fails on the default branch (tests, a deploy or any other workflow), Mergepace merges nothing except changes that fix main, recognised only from Mergepace's own records, never from labels or text: the pull request of a claimed fix-main task (the claim's head matches), or a revert pull request Mergepace opened in section 2. Today it keeps merging. The PR's check names what failed: "Waiting: \"deploy\" failed on main (since 14:10)". When no failing run has a name, it says "Waiting: tests are failing on main (since 14:10)".
- **Merges per hour cap:** `merge.max_per_hour` (default 30 per repository; 1–1,000; the pace's merge ceiling #718 is the throughput side, this is the safety side). Over the cap, merges wait in order; the Overview says so.
- **Stop after a bad merge:** when a merge Mergepace made is followed by red main within 30 minutes (and green before it), Mergepace stops merging in that repository until a person presses "Resume merging" or main is green again for 30 minutes (setting `merge.stop_after_break`: `until_person` · `until_green` (default) · `off`). Alert and notification say which merge. Neither this stop nor the merges per hour cap holds the fix for main (the pull request of the fix-main task Mergepace handed out), so main can turn green.
- **Files outside the task's `Paths:`**: new merge-rule condition `outside_paths` ("Changes files outside its task's Paths"), usable in custom rules; the ready-made sets send such pull requests to **a reviewer agent** at least (never "agent merges"). The check lists the files. Uses the same count as usage U3 (#292).

## 4. Stop everything, one switch

Extends stop-all (#724): **"Pause everything"** on the organization, project and repository Overview, and in the API and MCP. As launch design "Stop all" says: anyone with write access may pause; only admins may resume or change "until"; a start key or worker key may never resume. It:

- stops **merging**, starting agents and handing out work (running agents finish their current step and get `wait` with the reason `paused`; their claims stay held);
- optional **"until"** picked from a list (1 hour, tonight, tomorrow morning, a date): it resumes by itself then, with a notification; without one, until a person presses "Resume";
- the banner on every page of that level: "Paused by <person> since 14:02, until Monday 09:00. Nothing merges or starts." with "Resume";
- **Stop this run:** each running agent on the Agents screen has "Stop this run": its start key is cancelled at once (the agent's next call is refused with "stopped by a person"), its claim is released, and the launcher adapter's stop is called where the vendor has one. Pausing an agent stops new starts; "Stop this run" stops the current one.
- The pause how-to in the guide follows this; the API address is never shown on screen (ui design section 2).

## 5. Leaving Mergepace, and when it's down

- **Never lock people out.** "Require Mergepace's check" (ui design, Setup) keeps today's default (no bypass), and the Require screen offers one choice below the button: "Let admins merge by hand if Mergepace is down" (off), with "Looser: repository admins can merge without Mergepace's check" when ticked. Setup shows a row "If Mergepace is down, nobody can merge here" for rulesets without a bypass, with "Add an admin bypass" (same "Looser:" line), so people choose it knowingly.
- **"Stop using Mergepace"** on the repository and project Settings (admins): one page that lists what Mergepace left on the host and removes what it may remove, in order: its required check (first, so merges never get stuck), the status issue (closed), its labels (only those it created, and only if no open item carries them), launchers and their secrets, keys for this repository, then unlinks the repository. What it can't remove (a workflow file it suggested and the person merged, a vendor's own schedule) is listed with one link each. After uninstalling the App, Mergepace can't do this; the uninstall page in the guide lists the same items with links, and Setup warns before uninstalling.
- **When Mergepace is down:** agents that can't reach it stop after their current step (they never merge on their own); a guide page "Mergepace is down" says so and gives the two ways to merge by hand: the admin bypass if it's on, otherwise turning the check off on the host (steps per host from the adapter).

## 6. Who did what, and why

- **Audit log** per repository, project and organization (Report › "Everything that happened" gains a filter "Changes and actions"): every merge (by Mergepace, an agent or a person; the rule that allowed it; the commit), every setting or rule change (who, before → after, "Change back"), pauses and modes, keys made and cancelled, launchers added and removed, reverts. Kept 400 days (longer than other events; settings changes, merges and reverts are small), so "Change back" and the "why" pages work for that long; approvals behind a merge are copied into its audit entry, so they outlive the 30-day approval store. Download as CSV/JSON with "Download everything". Nothing goes only to the server log any more.
- **One "why" page per pull request and per task** (`/r/{…}/pr/{n}`, `/r/{…}/task/{id}`): a timeline of everything Mergepace decided about it with the reason in plain words: claimed by whom and why that agent, held and why, starts and why not, each merge verdict over time with the rule, approvals that counted and didn't (and why), the merge or undo. The host check, Overview rows, notifications and Stuck now link to it.

## 7. Task text that changed after it was approved

A task's `Paths:`, `After:` and body count as approved when a person with write access adds the task label (or creates the task in a non-host source). When **someone without write access** edits the task after that, or the editor can't be identified (fail closed: the host adapter reports the editor where it can; otherwise any change from the text at labelling counts as an outside edit), Mergepace treats it as not ready: `next_task` skips it with the reason `edited_after_label`, the task's "why" page and Setup's waiting list say "Edited by <author> after it was labelled; a maintainer re-adds the label, or presses Accept on this page, to use it" (Accept: on the task's "why" page, write access, signed in on the web). Edits by write-access people are taken as is. Extends tasks design "Untrusted text" (#252).

## 8. Changes no tests run on

Today a pull request that no CI runs on waits forever. New rule input: **"Needs no tests"**, a list of path patterns (picked from the folder tree, ui design "pick, don't type") whose changes may merge without any check, still under the merge rules' other conditions. Default: empty (as today: no checks, no merge). Adding a pattern shows "Looser:" first ("Changes in these paths may merge with no tests: …"). A pattern is refused, with the reason, if it could match any path the risky-files list matches (agents' instruction files, CI files, `.mergepace.yml`), so broad patterns like `**` or `*.md` are refused too. A pull request with no checks after 15 minutes that isn't covered gets a clear wait reason ("No tests ran on this change. If none should, add its folder to "Needs no tests"") and a Setup row. Repositories with no CI at all get a Setup row with the code host adapter's starter CI file (pre-filled, as "Files on GitHub").

## 9. Running Mergepace safely over time (server)

- **Rotating server secrets:** `MERGEPACE_TOKEN_KEY` and the webhook secret accept an **old and a new value** at the same time (`…_OLD`); everything sealed is re-sealed with the new one in the background; keys keep working; Setup (server admins) shows "Rotation finished: remove the old value". The App's private key: docs steps (the host allows two keys at once).
- **Worker and server versions:** each worker sends its version in every wait; the server answers `upgrade` (with the one line to update) when a worker is older than the oldest it supports; the Agents screen shows "Update this worker". Supported range: the last two minor releases (releases issue #988). Migrations are forward-only; rolling back the server is only allowed to a version that knows the newest migration (the deploy workflow checks).
- **A person leaving:** the People view (access design) and each person's page list **what they own**: launchers they added (and their sealed secrets), keys, repository-owned keys, connections, schedules. As the access design says, a launcher stops serving at once when the person who added it loses access; Setup then shows "Hand over: launchers added by <person>" with, per launcher, "Set up again" (an admin adds it anew with **their own** secret, pre-filled with everything except the secret; the old secret is deleted, never handed to anyone).
- **Private networks:** the server file gets `outbound: {allow: [CIDR or host…], proxy: <url>}` for addresses people type in (launcher URLs, trackers, notifiers). Server-only (not a level setting). Only the server operator can set it; the default stays "no private addresses, no proxy"; when set, Setup shows it to whoever runs the server as a "Looser:" row ("Mergepace may call these private addresses: …"). AGENTS.md's safehttp line gains "except addresses the operator allows in the server file" (AGENTS.md is changed only by a chat PR; build step 18's issue tracks it). Configured code hosts keep their own rule (#935).

## 10. Any agent, any client

- **MCP with keys:** `/mcp` also accepts an access key or start key in the `Authorization` header (`Bearer mpt_…`), with the same checks as the API: role-bound keys keep their launch design limits (a builder start key can't `approve_pr`), and the self-review rule applies; the Origin check is for browser sign-ins only and doesn't apply to header keys, which are refused if they arrive with a browser Origin from another site. This lets clients that can't do the sign-in flow (agents in CI, containers, Copilot coding agent, OpenHands) work. The OAuth sign-in stays for people's clients.
- **`mergepace start-info <start ID>`** prints the role text for agents started by a webhook that use the CLI instead of MCP.
- **Any agent through the worker:** docs/agents gains "Your own agent": what the command gets (the role text on stdin and in `MERGEPACE_PROMPT_FILE`, the environment, the working folder with `--clone`), what it must do (push a branch, open the pull request, exit 0), and short recipes for each agent the adapter list doesn't cover. An agent that can't open pull requests (e.g. one that only edits files) uses `--open-pr`: after the command exits, the worker pushes a branch and opens the pull request **with the agent's own git credentials on that machine** (the ones the agent would have used), never with Mergepace's App access. It's the worker acting for its person, so it's opt-in per worker.

## 11. First impression

- **Compare** page on the website and a README section: Mergepace next to merge queues and agent orchestrators, what each does, and how they work together (a merge queue after Mergepace's verdict is fine). Facts only, no claims about others beyond their own docs.
- **Try it** means Watch only (section 1) on the person's own repository; the website and the first run link there. No separate example repository (owner, 2026-11-07: dropped, #1035).

## 12. A security review before outside users (amendment, 2026-11-12, #987)

Before the hosted beta takes outside users, and again before the repository goes public, the server's code gets a security review (owner, 2026-11-07, #987). It is a task like any other, so agents do it and Mergepace hands it out:

- **Two independent reviews of the same areas,** each its own task, done by different agents (strong tier); neither reads the other's findings until both have filed theirs. Areas: sign-in and sessions (`internal/auth`, `internal/oauth`), access keys and start keys (`internal/agenttoken`), the GitHub App (`internal/ghapp`), approvals and the merge rules (`internal/approvals`, `internal/mergerule`), incoming webhooks and signatures (`internal/integration/sign`, the webhook handler), sealing (`internal/integration/secret`), calls to addresses people type in (`internal/integration/safehttp`), the API and MCP access checks (`internal/web/api.go`, `internal/web/mcp.go`), and outside text handed to agents (`internal/prompts`, task bodies).
- **Findings are issues, not text in the repository:** each is a `bug` issue labelled `launch` (or a line in a Polish issue when it can't be misused), with file:line, what someone could do with it, and the fix; no step-by-step misuse. A finding that lets someone in without access, see a secret, or loosen a rule blocks launch.
- **What the review's pull request changes:** one line in a new `docs/security-reviews.md` (date, the main commit reviewed, the areas, how many findings and their issue numbers), so a person can see what was reviewed and when. It changes no code; fixes are their own tasks, made by the planner from the issues.
- When both reviews are in, the planner posts a summary on #987 (findings found by one review only are kept; duplicates are closed against the first).

## 13. Deleting your data, privacy and terms (amendment, 2026-11-12, #984)

Before outside users, people can delete what Mergepace keeps about them, and can read what it keeps and for how long (owner, 2026-11-07, #984). Nothing here changes a merge rule or an access check.

- **"Delete my account"** on the person's own page (access design; for now `/account` holds only this). One confirmation lists what goes, then one red "Delete my account" button: their sign-ins, the access keys and start keys they made (cancelled at once), the launchers they added and their sealed secrets (deleted, never handed over; Setup then shows section 9's "Hand over" rows; until build step 17, the launchers are simply removed). Launchers saved before account IDs were kept count for whoever holds their login now; the confirmation lists those it can't tell are the viewer's, to remove on the repository's Agents page first (amended 2026-11-21, #3014, PR #3277), their connections and schedules. History keeps what happened, with "a deleted account" in place of their login, so "who did what" (section 6) still adds up. Signing in again later starts a new account.
- **"Delete this organization's data"** on the organization's Settings (admins of the organization on the code host); until that page exists, it sits on "Stop using Mergepace" for the organization's admins. The same kind of confirmation, listing per area what goes: settings at every level below the organization, projects, launchers and their secrets, keys, claims, usage, stats and history. Sealed secrets go first, then the rest in batches, so a large organization doesn't slow the server; the page shows "Deleting… (n of m)" until it's done. It changes nothing on the code host: what Mergepace left there is section 5's "Stop using Mergepace" list, linked from the confirmation.
- **Uninstalling the App** from every repository of an organization deletes that organization's data after **30 days**, the same way. Setup's uninstall warning (section 5) and the uninstall guide page say so; installing again within the 30 days keeps everything.
- **What Mergepace keeps, in one place:** a guide page "What Mergepace keeps" lists each kind of data, why, and how long, taken from the limits the code already has (no new retention rules in this step). The privacy page links to it.
- **Privacy and terms pages:** `/privacy` and `/terms` show text the server operator provides (two paths in the server file). When set, sign-in and the footer link to them; when not set (most self-hosted servers) there are no links. The hosted server's wording is the owner's (#1211).

## Mockups and words

New screens and states use existing patterns: the mode is the Rules page's one-choice pattern; "Pause everything" is the Overview's filled button only when nothing else waits; "Stop this run", "Undo this merge" and "Stop using Mergepace", "Delete my account" and "Delete this organization's data" are outlined red buttons that ask first. Names: "Watch only", "Hand out work", "Full"; "Undo this merge"; "Pause everything" / "Resume"; "Stop this run"; "Stop using Mergepace"; "Needs no tests".

## Build order (each with tests; each its own issue)

1. Merge brake: main-red facts into the merge decision (today only route and dispatch read them), then no merging while main is red (except fixes), merges-per-hour cap, stop after a bad merge (strong; two reviewers).
2. Mode: Watch only and Hand out work, "would have" events (strong).
3. Report › "What Mergepace would have done"; first-run default Watch only (after 2, #1001).
4. "Undo this merge": a revert method on the code host side (with the hosts design's interface, after its core steps), then the button.
5. Auto-revert, opt-in (after 4, 1).
6. Pause everything with merging and "until", banner, screen (extends #724).
7. Stop this run (start key cancel, claim release, adapter stop).
8. Admin bypass choice on the required check (off by default), Setup row for rulesets without one (sensitive).
9. Stop using Mergepace page; uninstall guide page; "Mergepace is down" guide page.
10. Audit log with actions and setting changes, download.
11. "Why" page per pull request and per task.
12. Edited after labelling (tasks; extends #252).
13. `outside_paths` merge-rule condition and ready-made sets (after #292).
14. "Needs no tests" and the no-checks wait reason, starter CI row.
15. Rotating server secrets (old + new values, re-seal).
16. Worker version check and supported range; rollback guard.
17. A person leaving: what they own, "Set up again" for their launchers.
18. Outbound allow list and proxy for private networks (server-only, "Looser:" row; AGENTS.md line via a chat PR).
19. MCP with access and start keys; `mergepace start-info`.
20. "Your own agent" docs and `--open-pr`.
21. Compare page and README section.
22. (Dropped: example repository, #1035.)
23. Security review before outside users: two independent review tasks (section 12), each adding its line to `docs/security-reviews.md`; again before the repository goes public.
24. "Delete my account" (section 13; strong).
25. "Delete this organization's data", batched, and deleting 30 days after the App is uninstalled everywhere (section 13; strong; after 9).
26. "What Mergepace keeps" guide page; `/privacy` and `/terms` from the server file, linked from sign-in and the footer (section 13).

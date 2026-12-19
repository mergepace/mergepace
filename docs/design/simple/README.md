# Simple by default (design, 2026-12-18)

> Amended by docs/design/recovery/README.md (2026-12-19): Rules gets one more normal-view question, "When work gets stuck" (Tell me · Fix what's safe, then tell me · Off), and its Advanced holds who works it out and the limits. Where they differ, that file wins.

Owner request (2026-12-18, after a full test of the site and app): "review all the features we have and their options: can we simplify them or the process to set them up? Same for agents: all the app needs to be idiot proof." Decided the same day: the proposal below goes in as a design, then issues (all `launch`); one routine by default, with tiers kept only where they save tokens; with one repository, the organization page hides Rules and How much.

> This design amends docs/design/ui ("Layout (amendment, 2026-11-20)"), docs/design/launch (agent setup and tiers), docs/design/orgs (organization tabs) and docs/design/usage (suggestions). Where they disagree with this file, this file wins. Nothing here loosens a rule: every default below is today's default, and every looser change still asks "Looser:" first.

## Problem

Counted on the live app (9452c61, 18 Dec), for one repository:

| Page | Settable controls | Buttons | Words |
|---|---|---|---|
| Team | 32 fields + 4 choice groups | 60 | 1,261 |
| Rules | 24 fields | 25 | 1,488 |
| Rules › Customize | 287 fields | 121 | 934 |
| Today | 9 fields | 17 | 2,381 |
| Organization (rules) | 9 fields + 10 "Change" | 6 | 947 |
| Organization › How much | 12 "Change" | 1 | 238 |

- **About 70 settings** a person can change for one repository (3 modes; 5 merge-rule lines; 10 merge-safety settings; 4 limits plus 10 "More limits"; 4 team choices; 5 + 4 ways to add an agent, each with a task size), most of them shown twice (organization and repository).
- **Every row shows its level** ("Set here", "Use the server's value", "From server", "Locked", "Below this level: Repositories may set anything"), though a person with one repository has one level that matters.
- **Agent setup asks what a person can't judge:** a task size per routine, fewest and most agents, reviewers at once, 1 to 100,000 starts a day. The form says "one routine for every role" and also asks for a size, so covering light, standard and strong takes three routines and the page doesn't say so. On our own repository: 8 connections with the same name, 3 of them duplicates, 494 runs that did nothing in a week, 115 of 379 tasks given back, and no agent working while 9 tasks were ready.
- **Needs you mixes kinds:** real blockers, confirmations of the person's own changes (up to 24 days old), items that say "Nothing to do", flaky-test tasks to copy. Each kind has its own buttons; the counts differ between the headline, the list, the bell and Notifications.
- **Internal words reach the screen:** claim, Paths, head, launcher, set-aside, host client, starter rules, fresh base, train.
- **Phone layouts break** where a label sits beside its control (gaps of 180 to 230 px, buttons wrapping a word a line).

## Who has it

- A person with one repository and one agent: today they meet the same 70 settings as a company with 50 repositories.
- A team lead adding a second agent: they can't tell which connection does what, or whether they need another one.
- Anyone on a phone checking what needs them.

## The rules this design adds (for every page)

1. **One question per page in the normal view.** Each page shows the one or two choices most people make; everything else sits in one **Advanced** fold at the bottom, which shows how many values differ from the defaults ("Advanced · 2 changed"). Nothing is removed: Advanced holds every setting today's page has.
2. **Levels show only when they matter.** A row shows "Set by organization X" or "Locked by this server" only when a value from above applies to it. "Use the server's value" becomes a small **Reset** link, shown only when the value differs from its default. With one repository and no organization values, no row shows a level.
3. **One Needs-you set.** One function returns it; the Today headline, the Needs-you list, the bell, Notifications, Account, the home page and the digest count that set and nothing else. An item is in it only when a person must act. Each item has one sentence (what is wrong), **one** primary button that fixes it or opens the exact place, and "Why" as a link. Kinds:
   - **Blocked work** (stuck pull request, question, failing main): one button.
   - **Looser changes** fold into one item per admin, "N settings were made looser · Review", which lists each with who, when, before → after and Keep it / Undo (ui, "Saving"; #3089). It never expires: it clears for an admin only when that admin presses Keep it or Undo on every line, so a looser change is never accepted silently.
   - **Holds that need nothing** ("Landing is the limit: new work waits until fewer pull requests are open") are not Needs-you items: they show as the status line under the answer card.
   - **Flaky tests** fold into one item per job group ("Tests fail at random in 4 jobs · Make a task").
4. **Guard rails, not errors.** Controls only offer sensible values: Most agents 1 to 50, Reviewers 1 to 5, Agent starts a day 1 to 1,000 (Custom under Advanced keeps today's range for server admins); Fewest can never pass Most (the control moves both). A value outside the range can't be typed. A value already saved outside these ranges is kept and shown as Custom (Advanced) with what it is; nothing is changed by itself.
5. **Plain words only.** A test reads every template and fails on the words in the "Never on screen" list (claim, Paths, head, launcher, set-aside, host client, start ID, starter rules, fresh base, train, tier), outside Advanced and server-admin pages. On screen: task held, files, latest commit, connection, task size.
6. **Label and control stay together on every width.** One shared row component: label and help on the left, control on the right; below 600 px the control goes directly under the label (no gap), and buttons never wrap mid-word (they grow to full width instead). The answer card's text always wraps.

## Setup: three steps

Replaces the 9-step Set up flow (ui, "After launch › Set up") for a new repository. The 9 checks stay as the **Checklist** in the avatar menu.

1. **Install on GitHub** (as today; the code host adapter names its host).
2. **Connect your agent.** One tile, the first agent adapter's (Claude Code in the cloud): Copy the prompt → open claude.ai → paste the Fire URL and token → Save. The test runs by itself after Save ("Testing…", then Connected or what to fix). No role, size or "runs as" fields: the connection serves every role and every task size (see "Agents and tokens"). Other agents: a link "Another agent" opens today's other ways.
3. **How hands-off?** The three modes in plain words, one sentence each: **Watch only** (preselected for a new repository, as today), **Agents work, I merge**, **Fully automatic**. Picking more asks "Looser:" as today.

Then the page shows one button: **Write your first task**. Who works here starts on **Small team** when a reviewer can count, **Just me** otherwise (today's recommendation, applied instead of asked); merge rules start on today's defaults; limits start on Normal. A new repository is on Watch only, so these start nothing; when step 3 (or Rules later) picks more than Watch only, its "Looser:" card lists the roles the team preset adds (planner, reviewers) with the mode's lines, so nothing that adds work is applied without that card.

## Team: two questions

Normal view:
- **How busy?** Low · Normal · High (today's presets). Custom and its four steppers move under Advanced. **Fewest agents at once** is not shown in the normal view: while tasks are ready and fewer agents run than the size allows, Mergepace starts one (it already may; the setting stays in Advanced).
- **Who's on the team?** Just me · Small team · Full team (today's presets). Custom under Advanced.
- **Agents**: one row per role (Builders, Reviewers, Planner), each with one status sentence ("2 working · 4 tasks waiting", "None working: 9 tasks ready · Start one now") and one button.
- **Connections**: named by what they do ("Claude Code in the cloud · all roles · tasks up to strong"), never by their address.

Advanced: Custom numbers, usage budget, More limits, access keys, only known agents, older agents.

Automatic, so nobody has to tidy:
- **Duplicates merge.** A second connection of the same kind, address and token is refused at Save ("You already have this one"); existing duplicates show one row with "2 copies · Keep one" (Keep one asks first).
- **Silent connections pause.** A connection whose last 3 starts in a row got no call-back pauses itself, with a Needs-you item "Claude Code in the cloud stopped answering · Test it". It is decided when a start times out (an event), never by a timer; pausing only stops new starts (stricter), and Resume asks "Looser:" as today.
- **Old agent names fold.** Worked out when the page is drawn, from the saved last-seen time: no timer and no read of another service.

## Agents and tokens

Owner (2026-12-18): "what is best for token consumption, we want to save on that". What we measured on our own repository (Report, 7 days): standard tasks about 463k tokens each, strong tasks about 997k; 494 runs that did nothing; 115 of 379 tasks given back without a pull request; 3 duplicate connections; re-reviews of unchanged commits (#6695 fixed one cause). The waste is in empty and repeated runs far more than in the model a task runs on. So:

1. **One connection by default, serving every role and size.** The dispatcher offers any start to it. Its task size is **read, not asked**: the usage report of its first run carries the model (usage design, `message.model`); the agent adapter's tier preset maps the model to light, standard or strong (launch design, "A tier preset"); until a report arrives it counts as standard. A strong task never runs on a connection read as lighter (the "upward only" rule stays): it waits with a Needs-you item "1 strong task waits · Add a strong connection (one paste)".
2. **A second connection only when it saves tokens, and Mergepace says how much.** Once a week of usage exists, Team › Agents shows at most one suggestion:
   - "Small tasks could run on a lighter model: about N tokens of your plan a week" when light tasks are at least a quarter of the week's builder starts; the number is the measured difference between light and the connection's own size per task, times last week's light starts. Before a week of numbers: no suggestion.
   - "Security reviews need a strong connection" only when the repository's rules ask for a strong reviewer.
   Accepting opens step 2 of Setup with the size picked; dismissing hides it for 30 days.
3. **Empty runs count first.** "Runs that did nothing" over 10% of a week's starts is a Needs-you item naming the top cause the stats already know (no task free, task given back, claim refused, same commit already reviewed) and its one fix. This is the largest token saving we have measured.
4. **A given-back task isn't offered again unchanged.** A task given back twice without a pull request in 24 hours waits with "Needs a look: given back twice" (one button: open the task) instead of starting a third run. (Today #6676 was taken and given back three times in 25 minutes.)

## Rules: one question

Normal view:
- **What's on now** (as today; "Always: nothing merges while tests fail" as a sentence, not a row).
- **Who checks agents' work before it merges?** Tests only · **A reviewer agent** (today's default) · A person. One tick: **Risky files always need a person** (off by default, as today; turning it on is stricter and saves at once).
- **What Mergepace does** (the three modes, same words as Setup step 3).

Advanced: Customize (the rule editor), Merge safety (10 settings), which pull requests come from agents, trusted statuses, merge train, Recent changes, Stop using. The repository's open pull requests ("What this means…") show in Advanced next to Customize, where the change can affect them.

## Organization page

- With **one** repository linked and no organization values set, the tabs are **Projects · People · Linked**; Rules and How much are hidden (owner, 2026-12-18) and the repository's own pages hold everything. They appear when a second repository is linked or a value is set at organization level.
- The tabs show which one is open (one shared tab component, as the repository tabs).
- The organization page opens on **Projects**.

## Phone

The shared row component (rule 6) fixes Today, Rules, Notifications and Team in one place. The header on a phone: logo, the path as one switcher ("mergepace/mergepace"), bell and avatar on the same row; tabs on the second row.

## Checked against the Principles (AGENTS.md)

- **What Mergepace does is unchanged:** tasks handed out by files, pace, merge rules from facts, agents started on events. Every setting stays (Advanced is its one home), every default stays, every looser change asks "Looser:" and stays a Needs-you item until each admin answers.
- **Agnostic:** the agent tile, steps and tier preset come from the agent adapter's Spec; the core names no vendor or model.
- **Events first, save don't recompute:** the size is read from saved usage reports; the token suggestion and empty-run item come from saved rollups when a page is drawn; silent connections are decided on a start's timeout. No new timer, no new read of another service.
- **No AI calls:** every new decision is a count or a comparison of saved facts.
- **Fail closed:** a connection with no report counts as standard, so a strong task never runs lighter; a given-back task waits instead of starting again.
- **Build once:** one row component, one tab component, one Needs-you function.

## What stays the same

Every rule, limit and default; "Looser:" before anything looser; Saved · Undo; Pause everything; Going away; the Why pages; one home per setting (ui, pattern 5): Advanced folds are that home, not copies.

## Out of scope

- Removing any setting (they move to Advanced, they don't go).
- Creating routines for the person (the routines API can't, launch design).
- New agent kinds.

## Build order (each its own issue, all `launch`)

1. **One Needs-you set** (rule 3) with the counts test (#6705 is the bug; this is the build).
2. **Shared row and tab components** for every width (rule 6; fixes #6718's layout part; org tabs).
3. **Advanced fold + levels only when they matter** (rules 1 and 2) on Team, Rules and the organization pages.
4. **Team: two questions**, connections named by what they do, duplicates refused and merged, silent connections paused, old names folded.
5. **Rules: one question** (the three-choice picker writes today's rule lines; Customize under Advanced).
6. **Three-step Setup** for a new repository; the 9 checks become the Checklist.
7. **One connection serves every size**: size read from the first usage report; strong tasks wait with one Needs-you item; the token suggestion after a week.
8. **Empty runs and given-back tasks**: the Needs-you item for runs that did nothing, and no third start of a task given back twice.
9. **Guard rails and plain words**: ranges, Fewest ≤ Most in the control, the "Never on screen" test.
10. **Organization page with one repository**: hide Rules and How much; open on Projects.
11. **Docs**: Getting started and Setup in detail match the three steps; every Help page uses the new names.

# The app, rethought (approved 2026-12-19)

Owner, 2026-12-19. **This design wins over `docs/design/ui` and `docs/design/simple` for anything a person sees in the app.** Their rules on what Mergepace does (merge rules, budgets, access, nothing gets looser) still hold; only pages, words and layout change here.

Mockups: [`mockups/`](mockups/), one file per screen, read as a spec (same template language as `docs/design/ui/mockups`). Numbers, names and pull requests in them are examples.

## Why

The app read as a tool for engineers: dense rows, internal words, few pictures, a different look from mergepace.com. It must work equally for engineers and for people who never read a diff.

## Goals

- Each page answers one question first, in one sentence.
- Pictures before words: the junction, step tracks, timelines and charts show what is happening; text explains.
- One button per problem. Engineer detail (files, branches, checks, logs) is always there, folded.
- One look with mergepace.com: same tokens, type and signal colours.
- Every feature the app has today keeps a home (table at the end).

Non-goals: new product behaviour; changing rules, budgets or access.
Anti-goals: a page that needs the docs to be understood; colour as the only signal; motion that can't be turned off.

## Look

- **Tokens** are the website's: pine `#10241E`, paper `#F2F4F3`, panel `#E3E9E6`, line `#CBD3CF`, go `#1F6F5C`, go-bright `#3FBF8F`, hold `#D9961A`, stop `#B8432F`, muted `#4A5E57`, body `#33463F`. Type: Barlow (text), Barlow Semi Condensed (headings, numbers), JetBrains Mono (only for commands and pull request chips). The palette and fonts live in `internal/web/static/palette.css` (light only, no app-only values), which the website copies at build time; the app's own tokens (backgrounds, text, states, light and dark) are in `internal/web/static/tokens.css`, built from it.
- **Light by default; dark follows the system** (`prefers-color-scheme`). Dark values are defined next to light ones in `tokens.css`; `palette.css` never changes with the theme, so the website is unaffected. The junction and the app bar are pine in both.
- **Signal colours mean state only**: green moving or done, amber waiting, red needs you, grey not started. Buttons and links use go green as the brand action colour. Every state also has a word or a shape (tick, `!` square, hollow circle).
- **Motion**: the junction animates gently (chips slide along lanes, a merge slides into main). Under `prefers-reduced-motion` nothing moves; state still updates in place.

## Getting around

- App bar (pine): logo, repository switcher (opens the workspace home), tabs **Today · Work · Team · Rules**, Help, Settings, a "N need you" pill (opens Needs you; hidden at 0), avatar.
- Report opens from Today ("Full report"). Task pages open from Work cards and Needs-you items.
- Phone (< 600 px): tabs move to a bottom bar; app bar keeps logo, switcher and the pill.
- Old routes redirect: `/r/{o}/{n}` → Today; `/tasks`, `/changes`, `/history`, `/pr/{n}`, `/task/{id}` → Work or the task page; `/agents`, `/usage` → Team; `/decisions`, `/security`, `/rules/*`, `/settings/merge` → Rules; `/digest`, `/account`, `/notifications`, `/stop` → Settings.

## Screens

Each screen's mockup holds the exact wording.

- **Today** (`Main.dc.html`, phone `TodayPhone.dc.html`): answer card (one sentence + Pause everything, Going away); **Right now** junction: a lane per working agent or open pull request, chips coloured by state, merges slide into main, a legend, and a "Not shown" line for waiting tasks; **Needs you**: at most 3 items from the one Needs-you set, each one sentence, one filled button, a "Why" link to the task; the rest fold as "N suggestions, no rush"; **This week**: three numbers and merged-per-day bars, link to Report.
- **Work** (`Work.dc.html`): a board, columns Up next → Working → Pull request → Review → Merging → Merged today. Column headers are neutral; each card's top edge shows its state. Cards: title and one plain note (why it waits, who works on it, how long). Card menu: Edit, Move up, Hand out again, Remove. Filters All / Needs you / Mine. "Add a task". Wide boards scroll sideways inside their box.
- **Task page** (`Task.dc.html`): title, state pill, Follow; step track (the six columns, with times); the one action needed (for a question: the agent's words and answer buttons, plus "Write my own answer"); "What happened" timeline in plain words; once merged, "Undo this merge"; a fold "For engineers" with files, folder held, checks, branch, GitHub link.
- **First run** (`FirstRun.dc.html`): four steps with a progress bar: pick the repository (with the flow picture), connect the first agent (one line to copy, waits live until it connects), how careful (Careful / Balanced / Fast), a four-card tour of the tabs. Replaces the three-step setup of `docs/design/simple`.
- **Team** (`Team.dc.html`): agents right now (cards with state); **Add an agent** as four pictured choices (chat app, scheduled routine, computer or server, CI), each leading to one line to copy and a live "connected" check; **How many at once** stepper with a lane picture and a plain hint; **When do they work** as a 24-hour bar per day group; **How much may agents use** as a budget bar; **People** with invites; Advanced fold: access keys, cancel all, only known agents, daily starts.
- **Rules** (`Rules.dc.html`): one choice Careful / Balanced / Fast; a picture of the gates each change passes (tests → reviewer → up to date with main → one at a time → main) that follows the choice; **What agents should know**: decisions, "Confirm as a decision?" for `Decision:` comments, house rules for agents; **When work gets stuck** (the recovery design's question); Customize fold: per-folder rules, required checks, security findings, loaded rules file, undo the last change.
- **Report** (`Report.dc.html`): one-sentence summary; suggestion cards (Apply opens the setting, Skip); merged per day against last week; where a change spends its time; was main green (day × hour strip, with a link to make one task); what each agent did. Week / Month.
- **Workspace** (`Workspace.dc.html`, replaces `Org.dc.html`): see `docs/design/workspace/README.md` (2026-12-19), which decides what the workspace pages hold: tabs Home · Rules · Team · People; Home has the answer card, Needs you across the workspace, projects with their repository cards, This week; project pages are Home narrowed to a project and hold no settings.
- **Settings** (`Settings.dc.html`): Notifications (needs-you alerts, daily digest, going away), Account, Plan (cloud only), Repository (export, stop using), Server (self-hosted admins only), Help (docs, report a problem).
- **Going away** (`Away.dc.html`): a dialog with the date and two choices; the rules and budgets never loosen.

## Shared parts (build once, use everywhere)

Every page is made only of these. Each is a template in `internal/web/templates/parts.html` (the older ones are the shared components in `layout.html`), with its data type in `internal/web/ui` and its CSS in `internal/web/static/app.css` under "Parts" or "Shared components": one component system, not two (owner, 2026-12-19), using only `palette.css` and `tokens.css` variables. A gallery page (`/dev/parts`, admins and local runs only) shows every part in light and dark, with its states.

| Part | Used for |
| --- | --- |
| app bar, bottom tabs | every page |
| page head | h1 + one help line + at most one filled button |
| answer card | the one sentence on Today, org home, Report |
| needs-you item | one sentence, one filled button, Why |
| section card, fold | sections; Advanced / Customize / For engineers |
| task card, board column | Work |
| step track, timeline | task page; first run progress |
| choice cards | levels, add an agent, first run |
| stepper, hours bar, budget bar | Team |
| junction | Today (desktop and phone) |
| charts: bars, stacked bar, strip, sparkline, per-row bar | Report, Today, org home |
| toast with Undo, dialog | saves and confirmations |

A page that needs something not in this list gets a new part first (its own issue, added to the gallery), never a one-off.

## Words

`docs/design/simple`'s "Never on screen" list still holds (claim, Paths, head, launcher, set-aside, host client, start ID, starter rules, fresh base, train, tier), plus organization (except in a connected source's name), level, inherited, override and linked (`docs/design/workspace`). Also: "folder" not "path", "pull request" not "PR" in sentences (chips may show `#168`), "tests" not "CI", "agent" not "worker" except on the computer-or-server choice. Engineer words may appear only inside a "For engineers" fold.

## Accessibility

Every chart and diagram is an inline SVG with `role="img"` and an `aria-label` that says what it shows, or `aria-hidden` when the text beside it says it all. 4.5:1 text contrast in both themes. 44 px targets on phones. Real buttons, links and labelled inputs. The junction's live updates are announced politely, at most once a minute.

## Live updates

Server-rendered with htmx. The junction, the Work board and Needs you subscribe to the repository's event stream (server-sent events) and swap only the changed part. No client framework.

## Keeping later work on this design

1. Every issue that changes something a person sees has three lines: `Design: docs/design/app/README.md`, `Home: <tab › section>` (from the table below or "Where a new thing goes"), `Parts: <parts used>`. The planner doesn't mark it agent-ready without them.
2. **Where a new thing goes**: something that needs a person → a Needs-you item (and the task page); a choice → a question on Rules or Team, with a picture if it has steps; detail → a fold; about one task → the task page; numbers → Report (headline numbers also on Today); account or notification → Settings; per-workspace → the workspace's pages (`docs/design/workspace`).
3. Checks in `internal/web` tests: templates have no `style=` attributes and no colour literals outside `palette.css` and `tokens.css`; every `<svg>` has `aria-label` or `aria-hidden`; rendered pages contain no "Never on screen" word outside a "For engineers" fold; every page has the app bar, one `h1` and at most one filled button; browser tests run each page in light and dark at 390 and 1280 px with an accessibility scan.
4. Reviews treat a page that differs from its mockup, or a one-off part, as blocking.

## Every feature has a home

The full table is `mockups/Features.dc.html` (19 Dec: checked against all templates and routes in `internal/web`). Summary: status, pause, away, main broken, security, notifications → Today; tasks, why a task waits, hand out again, answer a question, follow, undo a merge, history → Work and the task page; connect agents, workers, keys, known agents only, agents at once, hours, budget, people → Team; levels, merge rules, required checks, agent rules, decisions, stuck work, loaded rules, undo → Rules; suggestions, make one task → Report; repositories, projects, connected sources, workspace defaults, people → the workspace's pages; account, digest, notifications, plan, stop using, server admin, help, report a problem → Settings.

## Left to the builder

Exact breakpoints between 600 and 1280 px; chart axis ticks; the junction's lane order when more than six lanes (show the six most recent, then "N more"); animation timing within "gentle" (under 10 s per lane, ease-in for merges).

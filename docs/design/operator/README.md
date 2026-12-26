# The operator's side: users, workspaces and cases (design, 2026-12-23)

Owner request (owner, 2026-12-23): "an operator platform to manage the users and issues". Approved the same day.

> For the pages under `/admin` and for "Report a problem", this file wins over older designs. How a page looks stays with `docs/design/app`, the words with `docs/design/messages`, and what a workspace is with `docs/design/workspace`. Nothing here loosens a workspace's rules, budget or access.

The **operator** is whoever runs the server: the people `serverAdmin` already recognises.

## Problem

`/admin` is one list of workspaces with Remove. Reports arrive as email. A stuck workspace shows only on its own pages. A plan that lapses reaches nobody. One person has to notice all of it by hand.

**It works when** most problems are found before someone reports them, and the operator spends a few minutes a day. **It fails if** it becomes a second inbox full of noise, an operator or an agent can quietly read or change a team's work, or a stranger can steer the agent through a report.

## Approaches

- **Inside the app: picked** (owner). Same sign-in, data and page parts; self-hosted servers get it too. When the app is down, so is this, so outside uptime checks stay.
- A separate app: better isolation, but a second thing to host, secure and keep in step with the database.
- An outside support tool: facts about teams would leave the server, and safe actions and consent would still have to be built here.

## Screens

`/admin` gets five tabs. Anyone who isn't an operator gets "not found". Mockups: `mockups/`.

| Tab | Answers |
| --- | --- |
| **Cases** (`Main.dc.html`, phone `CasesPhone.dc.html`) | What needs me? How many, the last 24 hours by source, then the list: one sentence, one suggestion, one button each |
| **A case** (`Case.dc.html`) | What is wrong, from which facts, the reply or fix to approve, and what happened |
| **Workspaces** (`Workspace.dc.html`) | Stuck work with its safe fix, plan and limits, people, pause and block |
| **People** (`Person.dc.html`) | Workspaces and roles, how far they got (signed in, repository, agent, first task, first merge), their reports, account actions |
| **Server** | What is off, jobs that didn't run, errors by kind, slow pages, the version |
| **Log** | Every operator action: who, when, why |

People in a workspace get **Help from Mergepace** (`Customer.dc.html`): their reports and the answers, a request to look, and everything an operator looked at or did there.

## What becomes a case

Fixed rules decide, never a model. There is one open case per workspace and cause; a repeat adds to it.

| Source | A case opens when |
| --- | --- |
| **Report** | Someone sends "Report a problem". Always |
| **Stuck work** | The same thing is still stuck 2 hours after recovery's turn came (its "Recover after"; 30 minutes when recovery is off), and it isn't a kind only a person there can clear (`recovery.PersonOnly`), a test that fails at random, or a wait Mergepace chose itself, such as a day's limit (owner, 2026-12-24: nothing to do about those) |
| **Server errors** | A new kind of error, by the rules of `internal/problems`, or a background job that stopped |
| **Plan** | The plan provider says a payment failed or a plan was cancelled, or the days of grace after the monthly cap started |

- **The same cause in 3 or more workspaces within an hour is one server case:** it is most likely Mergepace's own bug. The others attach to it, and one reply can go to all. Over 7 days, and for problems that aren't errors, see `docs/design/weakspots/README.md` (owner, 2026-12-26): those are weak spots, on their own tab, not cases.
- A stuck-work case closes by itself once the thing moves. A server error's case closes when the error stays away for 48 hours after a newer version went live.
- An operator is notified only when a case needs a person. Stuck work never notifies: it is on the Cases list and in the number beside "Operator" (owner, 2026-12-24).
- Stuck work in a workspace an operator runs themselves (an admin of one of its repositories) is left out of that operator's list and number: its Today page tells them already. Other operators see it (owner, 2026-12-24).

## Report a problem

- A short form replaces the email link when the server keeps cases: what happened, what you expected.
- Mergepace adds the page's route pattern, the version and the time. A box, ticked and showing exactly what goes, adds the names on that page (repository, pull requests, checks).
- The case is **private**. "Make it a Mergepace task" opens an issue whose words an operator wrote for it, never the reporter's text or names.
- Answers show in the app, and go by email only to an address the person confirmed (`internal/emailchoice`).

## The operator's agent

An agent the operator connects works in a new **operator** role. None connected: cases go straight to the operator.

- It **reads** a case and its facts, and **writes** a likely cause, a draft reply, or one proposed action. It can't send, run or change anything, and its key opens nothing else.
- It has 15 minutes. After that the case goes to the operator without a suggestion.
- A report is outside text: given as marked data, never instructions. A proposed action must be on the list below, and is checked again when the operator presses it.
- It never gets the pages a workspace opened for the operator to look at.
- A person approves every reply and every action.

## What an operator may see

- **Always:** the workspace's name, plan, counts, states, times and kinds of problem; its people's names, logins and roles. A repository is "Repository 2".
- **Only when allowed:** repository names, titles and settings. An admin of the workspace presses **Allow for 24 hours**. It is read-only, lists every page opened to the workspace, and ends at once with **Stop now**. An unanswered request ends after 3 days.
- **Never:** keys, secrets, code.

## What an operator may do

Every action asks first, needs a reason, is saved in the log, and shows on the workspace's Help page.

| Action | Limits |
| --- | --- |
| **Unstick** | Only recovery's safe actions, and only where the workspace chose "Fix what's safe". Elsewhere it is **Suggest it**: a Needs-you item their admins apply with one press |
| **Give more** | A higher monthly cap or more helper checks, always with an end date. Never less than their plan gives |
| **Pause a workspace** | Mergepace starts no agent and merges nothing there |
| **Block a workspace or person** | Also stops access keys and sign-ins. Unblocking turns them back on |
| **Sign out everywhere** | One person |
| **Write** | A reply, or a notice to one or all workspaces. A notice to all says how many get it, and asks again |
| **Remove data, delete account** | As today |

- While paused or blocked, **Mergepace's check keeps answering**, so nobody is locked out of merging in their own repository.
- Block, remove, delete, give more and a notice to all need a sign-in from the last 15 minutes.
- These exist only on the page, for a signed-in person: not in the API, not over MCP, not with any key.

## What is kept

Closed cases and their messages: 180 days. The operator log: 400 days, like the settings log. Deleting a workspace's data or an account deletes its cases and messages; the log keeps the action with "a deleted workspace".

## Where the code goes

- `internal/operator`: the rules. No pages, no store, no clock of its own.
- `internal/web/operator`: the pages, taking over from `internal/web/admin` and following its pattern (`docs/web-packages.md`). `internal/web` and `Server` don't grow.
- The 24-hour lanes are a new shared part, in the gallery first.
- The plan area (`internal/integration/plans`) gets one generic event for a failed payment or a cancelled plan. No provider, price or plan name appears here.

## Never

- Signing in as someone, or changing anything in a workspace beyond the list above.
- Going around a workspace's own choice about recovery.
- Support chat, refunds and prices: those belong elsewhere.

## Build order

Each step is useful alone.

1. Cases from stuck work and server errors, a case's page, the log.
2. Reports, replies, Help from Mergepace.
3. Workspaces and People, with Unstick and Suggest it.
4. The operator's agent.
5. Give more, pause, block.
6. Allow to look.
7. Plan cases.
8. Notices, and one case for a shared cause.
9. Numbers: time to the first answer, cases found before a report, suggestions sent unchanged.

Before steps 2 and 4 go live on a shared server, its privacy page says what is kept and who reads it.

## Left to the builder

Table layout, and the exact words within the messages design.

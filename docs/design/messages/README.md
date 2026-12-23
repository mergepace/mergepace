# Messages: what Mergepace writes, where, and how (design, 2026-12-22)

Owner, 2026-12-22: review every message Mergepace leaves or shows, and set one format and one way of writing for the next ones. **This design wins over the others for the words of a message.** `docs/design/app` still decides pages and parts, `docs/design/workspace` the words for workspaces, and the merge rules what is allowed. Nothing here changes a rule, a permission, a check's status or who gets told.

A **message** is any text Mergepace writes for someone: a check on a pull request, a comment, an issue, a pull request it opens, a Needs-you item, a notification, an email, the digest, a line after a save, an error, an empty page, an answer to an agent, a line in the terminal. Comments agents post follow it too, because Mergepace gives them their words.

Owner's decisions (2026-12-22):

- On GitHub the **check** carries the state. A comment only when a person must act or Mergepace did something.
- Agents' comments use the same format.
- **"Tests"** everywhere, not "CI". "CI" stays on setup pages and in engineer details.

## The rule

Every message answers three questions, in this order, and stops:

1. **What** happened, or what is it waiting for?
2. **Why?**
3. **What next**, and who does it? If nobody has to do anything, say "Nothing to do" and what will happen.

> **Blocked: tests failed.** `test (web)` failed on the latest commit. **Next:** Mergepace starts an agent to fix it.

The first line must make sense alone. It is all a phone, a list of checks or an inbox shows.

## Who reads it

Write for someone who runs agents but may never read code. An engineer needs more, so give it to them, folded under **For engineers** (files, commits, rule lines, setting keys, IDs). Never make the first line depend on the fold.

Agents are the one other reader. Their answers have their own section below.

## State words

A message about a pull request, a task or an agent starts with one of these. The same state always has the same word, on GitHub, in the app, in email and in notifications.

| Word | Means | Who moves it |
| --- | --- | --- |
| **Ready to merge** | Every rule is met | Mergepace, or a person where people merge |
| **Waiting:** | It moves on by itself | Tests, an agent or Mergepace. Say which |
| **Needs a person:** (GitHub, email) / **Needs you:** (app) | Nothing moves until a person acts | A person. Name the one action |
| **Blocked:** | It can't merge as it is; something must change | An agent or a person. Say which |
| **Can't tell:** | Mergepace couldn't read a fact, so it holds | Mergepace tries again. Say when |
| **Watching only:** | Mergepace says what it would do and does nothing | Nobody |
| **Merged**, **Closed**, **Fixed** | It's over | Nobody |

"Waiting" is never used when a person has to act. That is the most costly mistake a message can make: the person reads it and leaves.

## Writing rules

**Content**

1. **One message, one thing.** Two problems are two messages, or one that counts them ("3 pull requests need you").
2. **Say what is true now**, not how Mergepace worked it out. "Rule 1 matches: if CI isn't green" is how; "Tests failed" is what.
3. **Never say the same thing twice** in one message. If the title says it, the text doesn't repeat it.
4. **Name the thing**: `#354`, `acme/app`, the test's name, the setting as it reads on screen. Never "this item" or "an error occurred".
5. **One next step**, the easiest that works. Others go under the fold or in the docs.
6. **Say who**: "An admin turns it on", "Mergepace tries again". Not "it should be turned on".
7. **If something failed, say what didn't change**: "Nothing changed", "Your claim is kept".
8. **Numbers over words**: "2 of 3 approvals", not "more approvals are needed".
9. **Say only what the facts support.** "Mergepace starts an agent to fix it" is written only where Mergepace starts agents and one may still start. Otherwise the next step is a person's, and the state word is too.
10. **A guess is marked as one**: "Suggested by the helper:" goes before anything a model wrote.
11. **End every state.** A message that says "Waiting" is replaced when the wait is over, also when the pull request was merged or closed by hand.

**Style**

- Plain, short, present tense. "Mergepace" is the subject, never "we" or "I".
- Sentence case. A full stop after a sentence; none after a title, a button or a pill.
- At most 20 words a sentence.
- Contractions are fine: "can't", "couldn't", "isn't".
- No "please", "sorry", "oops", "successfully", "invalid", "just now", "simply". No exclamation marks, no emoji, no dash used as punctuation. The marks ✓ ✗ ! are allowed in lists of checks, always with a word.
- Whole sentences in the code, with named blanks (`{ref}`, `{count}`). Never glue half sentences together: they can't be translated or searched, and they break grammar.
- The host's own name ("GitHub") comes from its adapter. Never "the code host" on screen.

**Buttons and links**

- A button is a verb and its object, at most 3 words: "Run tests again", "Open pull request", "Allow it". Not "OK", "Submit", "Open", "Click here".
- A message and its button use the same verb.
- Link text says where it goes: "[Why it waits](…)". Never a bare address or "[Open](…)".
- Every message about one pull request or task links to its page in Mergepace.

**Numbers, times and names**

| Thing | Write | Not |
| --- | --- | --- |
| How long | `45 min`, `3 h 20 min`, `4 days` | `3.3 h`, `95 minutes`, `1025.0 h` |
| How long ago | `4 min ago`, `2 days ago` | `4 minutes ago` on one page, `4 min ago` on the next |
| A time today | `15:04`, the reader's time in the app; `15:04 UTC` outside it | |
| Another day | `Tue 22 Dec, 15:04 UTC` | `Dec 22 15:04`, `15:04 UTC on Dec 22` |
| Count | `1 task`, `3 tasks`, `1,000` | `1 task(s)` |
| Part of a whole | `2 of 3` | `2/3` in a sentence |
| List | `a, b and c`; more than 3: `a, b, c and 4 more` | every item |
| Pull request, task | `#354`; add the repository when the reader isn't in it: `acme/app #354` | `PR #354` |
| Commit | 7 characters, as code: `ff90a6b` | the full SHA (except the line Mergepace reads, below) |
| Agent | its role: "a reviewer agent"; its short name if two could be meant | name with connection ID, start ID or key maker |
| Person | their login without `@`, only when it matters who | `@login` (it notifies them) |
| Setting | “Agent starts a day” in plain text, **bold** in markdown | `limits.starts_per_day` outside the fold |

## Words

`docs/design/app` ("Words") and `docs/design/workspace` ("Words") hold the lists. They apply to every message for a person, wherever it is written, not only to pages. In short, with what this design adds:

| Not | Write |
| --- | --- |
| CI, CI isn't green, CI checks | tests; "tests failed", "tests are running", "tests haven't started" |
| claim | "has the task", "took the task", "gave it back" |
| Paths | the files the task may change |
| head | the latest commit |
| base branch, base moved | the branch's name: "`main` has changed since the tests ran" |
| launcher | connection |
| tier | task size |
| train | "tested together with 3 others" |
| code host | the host's name, "GitHub" |
| can be merged, may merge, allowed to merge | ready to merge |
| matches rule 1, line 1 | say the reason; the rule goes under the fold |
| organization (Mergepace's) | workspace |
| Agents page, Agents tab, Agents screen, Setup tab, Overview | Team, Set up, Today |
| holds, on hold, set aside | waiting, or needs a person: pick the true one |

## Where a message goes

One event has **one home**. Other places may point to it, never tell it again in other words.

| What happened | Home | Also |
| --- | --- | --- |
| A pull request's state | The check on GitHub | Its card on Work, its task page |
| A person must act | Needs you (Today) | One notification; email if they chose it; the status issue where it is on |
| Mergepace changed something on GitHub (undid a merge, opened or closed something) | A comment or the new pull request itself | Notification |
| An agent stopped and a person must decide | A comment on that pull request or issue | Needs you |
| Main broke, everything paused, tests don't start | Today's answer | Notification, email |
| A setting was saved | The line next to it, with Undo | Notification to other admins only when it is looser |
| Something didn't work | Where the person pressed | nowhere else |
| Numbers, trends | Report | Digest |
| Progress, retries, refusals an agent handles itself | The task page's timeline | nowhere else |

**Mergepace comments only when** a person must act there, Mergepace did something there, or it asks an agent's question. Never for progress, a state the check shows, or something it already said. The same cause again edits the first comment. Comments stay opt-in, as `AGENTS.md` says.

**Send once.** One problem is one notification until it is over. A fix closes it ("Tests failed on main in acme/app and pass again"), it doesn't add a second open line.

## Formats

### Check on a pull request

- **Title**: state word and reason. At most 60 characters, no full stop.
- **Text**: one or two sentences of why, then **Next:**, then the facts as a list, then the fold, then links.

```markdown
A reviewer agent must approve before this can merge.

**Next:** nothing to do. Mergepace has started a reviewer.

- ✓ Tests passed
- ! Approvals: 0 of 1
- ✓ Up to date with `main`

<details><summary>For engineers</summary>

Rule: "Everything else", from this repository. Commit `ff90a6b`.
Principles: ✓ No secrets in the code · ✓ Tests come with code

</details>

[Why it waits](…) · [See the rules](…)
```

Titles, today and new. The check's status and conclusion stay exactly as they are; only the words change.

| Today | New |
| --- | --- |
| Can be merged: agent merges | Ready to merge |
| Can be merged: reviewer agent approves | Ready to merge |
| Waiting for CI to finish | Waiting: tests are running |
| Waiting: no CI checks on this commit yet | Waiting: tests haven't started |
| CI failed: fix it or run it again | Blocked: tests failed |
| CI didn't finish: re-run once | Blocked: tests didn't finish |
| CI was stopped: run it again | Blocked: tests were stopped |
| Waiting: mark it ready for review | Waiting: it's still a draft |
| Waiting: reviewer agent approves | Waiting: a reviewer agent must approve |
| Waiting: 2 reviewer agents approve | Waiting: reviewer agents, 1 of 2 approved |
| Waiting: 1 person approves | Needs a person: approve it |
| Waiting: 2 people approve | Needs a person: 1 of 2 approved |
| The merge rules don't allow merging this | Blocked: your rules say nobody merges this |
| Waiting: main moved under this pull request | Waiting: tests must run with the latest main |
| Waiting: #12 merges first | Waiting: #12 merges first |
| Waiting: in merge train #7 | Waiting: being tested together with 3 others |
| Waiting: tests are failing on main (since 14:05 UTC) | Waiting: main is broken since 14:05 UTC |
| Waiting: merging is paused here; … | Waiting: merging is paused until 14:00 UTC; with no end set, Needs a person: merging is paused |
| Waiting: can't tell yet whether tests pass on main | Can't tell: main's tests couldn't be read |
| Waiting: can't tell yet whether another pull request goes first | Can't tell: which one merges first |
| Not decided: more than 1,000 reviews | Can't tell: too many reviews to read |
| Not decided: can't tell who built it | Can't tell: who built it |
| Not decided: needs the server's database | Can't tell: Mergepace's database is down |
| The rules changed, checking again | Waiting: rules changed, checking again |
| A principle fails: Tests come with code | Blocked: fails “Tests come with code” |
| Waiting for review: Tests come with code | Waiting: a review of “Tests come with code” |
| Mergepace is watching: it would allow this change | Watching only: it would merge |
| Mergepace is watching: it would hold this change | Watching only: it would wait |
| (none: the last state stays) | Merged / Closed without merging |

"Waiting: a reviewer agent must approve" is for repositories where Mergepace can start a reviewer. Where it can't, the title is "Needs a person: start a reviewer".

Where people do the merging, "Ready to merge" has "**Next:** a person with write access merges it."

"Merged" must never let another pull request on the same commit through, nor a closed one that is opened again. The build issue settles how (it touches the merge check, so it goes to the strong reviewer).

### Comment by Mergepace

First line: bold, what happened. Then why, then **Next:**. At most 60 words outside the fold. A last small line says why it was posted and how to stop it.

```markdown
**An agent stopped without fixing this.** It gave no reason.

**Next:** Mergepace starts a stronger agent. If that one stops too, a person has to look.

<sub>Posted by Mergepace · [What happened](…) · [How to turn this off](…)</sub>
```

Words an agent or a person wrote go in a code block or a code span, with who said it before them: "The agent's last words:".

### Question asked for an agent

Mergepace reads the first line, so it stays exactly `Question: …`.

```markdown
Question: `Should old links redirect or show an error?`

An agent working on this task needs the answer to go on.

**Next:** answer here, then remove the `needs-answer` label.
```

### Issue opened by Mergepace

- **Title**: kind and name: "Flaky test: TestLogin".
- **Body**: what was seen, the proof (one link), what to do, "Done when:", then `After:` and `Paths:`, then the small line: the layout of every task (tasks design, "One task format"). Lines the task list reads stay on their own line, spelled exactly so.

```markdown
`TestLogin` failed and then passed on the same commit, `d603c74`. Nothing changed in between, so the test is unreliable.

[See the run that passed](…)

**Next:** find why it fails at random and fix that. Don't skip it or add retries.

Done when:
- [ ] It passes 50 times in a row.

Paths: internal/web/login_test.go

<sub>Opened by Mergepace · [How to turn this off](…)</sub>
```

### Pull request opened by Mergepace

- **Title**: what merging it does: "Turn on Mergepace's status issue". A revert keeps "Revert #12: title".
- **Body**: what changes when it is merged; why it exists, and who asked if someone did; **Next:** what to do with it.

```markdown
Undoes #12, which broke `main`: tests passed before it merged and failed after.

**Next:** merge this to get `main` working again, or close it if you fix it another way.

<details><summary>For engineers</summary>

Merged by Mergepace on Tue 22 Dec, 15:04 UTC under "Everything else". Setting: `merge.auto_revert`.

</details>
```

`Fixes #12` stays on its own line, first, where the pull request finishes a task.

### Status issue ("Mergepace: waiting for you")

Title stays, because Mergepace finds the issue by it. Each line is one Needs-you item in the same words as Today, with one link that names the action.

```markdown
**2 things need a person.** Mergepace updates this list and closes the issue when nothing is left.

- `main` is broken: tests have failed for 45 min. [See what failed](…)
- #42 couldn't merge: GitHub refused it. [See why](…)

<sub>[How to turn this off](…)</sub>
```

### Needs-you item

- **Title**: the problem, at most 6 words, no state word (the list already says it needs you).
- **Line**: why, at most 12 words.
- **One filled button** that does it or opens the exact place. "Why" is a quiet link. The rest folds under Details.

> **#42 needs your approval** · It changes how people sign in. · [Review it] · Why

### Notification

One sentence, at most 90 characters, with the repository's name. One button. No title.

> Tests are failing on main in acme/app. Nothing merges until they pass. · [See what failed]

### Email

- **Subject**: "Mergepace: " and the problem itself, with the repository, at most 70 characters. "Mergepace: tests failing on main in acme/app", not "acme/app needs a look". Several: "Mergepace: 3 things need you".
- **Body**: plain text. The same What, Why, Next. One link per problem, on its own line. A last line that says why they get it and how to stop it, for the reader, not for whoever runs the server.

```text
Tests have been failing on main in acme/app for 1 h 10 min.
Nothing merges until they pass. An agent is working on a fix.

See what failed: https://…

You get this because alerts for acme/app are sent to this address.
To stop them, ask whoever runs this Mergepace server.
```

### Digest

First line is the answer: "12 merged, 2 need you, main is green." Then **Needs you**, then **Merged**, then the numbers. A line with nothing to say is left out ("Stuck now: 0" says nothing). The server's version goes last.

### After a save

"Saved: Agent starts a day, 24 → 200" with **Undo**. Only name what changed. A looser change asks first: "Looser: " and one line per thing that gets looser, each saying what becomes possible.

### Error

Three short parts: **what didn't work**, **what state things are in**, **what to do**.

| Kind | Say |
| --- | --- |
| Couldn't save | Couldn't save {what}. Nothing changed. Try again in 1 minute. |
| Couldn't read | Couldn't read {what}. Reload the page in 1 minute. |
| Couldn't reach the host | Couldn't reach {host}. {State}. Try again in 1 minute. |
| Not allowed | Only {who} can {do it}. Ask one of them. |
| Not set up | {Feature} is off: {what is missing}. {Who} turns it on in {place}. |
| Wrong input | {The rule, as an instruction}: "Pick a number from 1 to 50." |
| Gone or changed meanwhile | {Thing} has changed since you opened this page. Reload to see it as it is. |
| Bug in Mergepace | Something broke in Mergepace. Nothing changed. [Report it](…) |

An error names the thing, never the machinery ("database", "payload", "form", "token router"), unless the reader runs the server. It never holds a secret, an address with a key in it, or another service's raw answer.

### Empty page or list

What will be here, and the one thing that fills it: "No tasks yet. Add one, or label an issue on GitHub `agent-ready`." When empty is good, say so: "Nothing needs you."

### Loading and old data

"Reading…" the first time. After that, the saved data with its age: "Updated 3 min ago".

### Timeline line

Past tense, who and what, then why if it isn't plain: "A reviewer agent asked for changes." No IDs.

### Terminal

The result first, on one line. Errors go to the error output, with the exact command to run next. Exit codes don't change with the words.

## Comments by agents

Mergepace's role texts (`internal/prompts`) tell agents what to post. The same three questions, the same first-line rule, with these additions:

- **Result first**, in one sentence a non-engineer understands. Commands, test names and logs go under **For engineers**.
- At most 80 words outside the fold, except a review that asks for changes.
- **Don't comment** to say you started, that you merged `main` in, that a claim was refused, or what the check already shows.
- Leave out a section that is empty. "Follow-ups: None" is only for a pull request's description, where the role text asks for it.
- No names of people, no secrets, no start IDs. No `Closes`, `Fixes` or `Resolves` before a number that isn't this task's.

| Who, when | First line |
| --- | --- |
| Builder, fixed what was asked | Fixed: {what}, in `ff90a6b`. |
| Builder, nothing to change | Nothing to change: {why}. |
| Builder, stopped | Can't go on: {why}. |
| Builder, needs an answer | `Question: …` (exact) |
| Builder, pushed but couldn't open it | `Pushed, pull request not opened: branch …` (exact) |
| Reviewer, asks for changes | `Review on {full SHA}: Request changes` (exact) |
| Reviewer, approves | No comment: the check says it. With follow-ups: "Approved `ff90a6b`." and the list |
| Reviewer, approves the same commit again | `Review on {full SHA}: Approve` (exact) |
| Planner, decided an idea | `Accepted: …` or `Not taken: …` (exact) |
| Planner, changed a task | Changed: {what} ({why}). |
| Any, a person must decide | `Needs a person: … Options: (1) … (2) … Recommended: (n)` (exact) |

A review that asks for changes:

```markdown
Review on ff90a6b18dbb9c30365f1fd086edb73a3526d488: Request changes

Two things to fix before this can merge.

1. **Old links stop working.** `login.go:42` drops the `next` address. Keep it, and add a test that follows an old link.
2. **No test for an expired link.** Add one in `login_test.go`.

For a person (not blocking)
- Tick the last box in #12.

Follow-ups (not blocking)
- `login.go:90`: the error text says "invalid"; say what to do.
```

Each finding: what goes wrong for a user, in bold; where; the fix.

## Answers to agents

Tool answers and the API talk to a program that acts on them.

- The **code** (`files_in_use`, `run_limit`) is the contract. It never changes with the words.
- The words next to it are one instruction: what to do now, then why. "Stop here: every free task touches files in use. Mergepace starts you when one is free."
- Tool names, field names and engineer words (claim, paths, commit) are fine here.
- Say whether to try again, and when. "Try again in 1 minute, at most 3 times." An answer that doesn't say so gets called in a loop.
- Words that came from outside (titles, logs, comments) are named as such and never mixed into the instruction.

## Lines Mergepace reads back

These are data, not prose. Don't reword, translate or decorate them; a change needs its reader changed in the same pull request.

- `Review on <full SHA>: Approve` / `Request changes`, `Principle <id>: Pass` / `Fail: …`
- `Question:`, `Owner?`, `Needs a person:`, `Options:`, `Recommended:`, `Answer`, `Accepted:`, `Not taken:`, `Decision:`
- `Planner run:`, `Builder run:`, `Reviewer run:`, `Improver run:`, `Giving this task back`
- `Paths:`, `After:`, `Done when:`, `How to check:`, `Not in this task:`, `Design:`, `Docs:`, "Follow-ups (not blocking)", "Pushed, pull request not opened"
- `Fixes #N`, `Closes #N`, `Part of #N`
- The titles "Mergepace: waiting for you" and "Flaky test: …", the check's name "Mergepace merge rules", and hidden markers (`<!-- … -->`)

Some code also cuts its own sentences apart: "Waiting: " (`check_run.go`), "Waiting for " (`org_stats.go`), " starts again" (`notify/fold.go`), "Stuck. " and " Already tried: " (`needsperson_recovery.go`), "Waiting for the agent to report the checks" (`repo_stuck.go`), "Saved: " and "Looser: " (`changemerge.go`), "Nothing was saved: " (`agentslimits.go`), and the UTC times pages turn into local time (`utcTimes`, `server.go`). Reword one of these only together with that code, and replace the cutting with a field.

## Safety

- Text from outside (titles, comments, logs, branch names) is quoted as code and named as someone's words. Notifications, emails and the status issue never carry it: numbers only.
- Nothing secret, ever: no keys, tokens, signed links or start IDs.
- A check or a comment on a public repository is public. No connection IDs, no "access key made by …", no emails.
- A message that a rule gets looser is never softened, shortened away or folded.
- `@` and `#` from outside text are neutralised, so a message can't notify a stranger or close an issue.

## How it stays this way

1. **One place in the code.** A message is a value, not a string built where it is used: state, what, why, next, action, detail. One package (`internal/message`) holds the type, the shared sentences (errors above) and one renderer per place: check, comment, issue, pull request, Needs-you item, notification, email. It builds on `internal/wording` (counts, lists, times, one duration format). The app's parts in `internal/web/ui` draw it on pages.
2. **A gallery.** `/dev/messages` (beside `/dev/parts`, admins and local runs only) shows every message in each place it appears, with example data, so all of them can be read in one sitting.
3. **Checks in the tests**, over every message in the catalogue, not only over pages: title and sentence lengths, the "Not" words outside the fold, a next step on every state but the finished ones, no bare addresses, no `@`. Words still to be fixed sit in a list that only shrinks, as `knownWords` does today.
4. **Reviews** treat a message that breaks this design as blocking, like a page that differs from its mockup.

Checklist for a new message:

- [ ] Does it need to exist? Is its home right, and does nothing else already say it?
- [ ] First line alone: do I know what happened and whether I must act?
- [ ] The right state word? "Waiting" only when nobody has to act.
- [ ] One next step, with who does it, or "Nothing to do".
- [ ] Would someone who doesn't read code understand it?
- [ ] What replaces it when it's over?
- [ ] Nothing secret, no outside text loose in it.

## What the review found (2026-12-22, main at f3da1f9)

Read: every text in the Go code (about 6,700) and the page templates (about 970), the role texts, the checks of the last 40 merged pull requests and the last 100 comments on this repository. Most sentences are already plain and say what to do. The problems are these.

| # | Finding | Evidence |
| --- | --- | --- |
| 1 | **The last word on a merged pull request is often wrong.** Nothing finishes the check when a pull request is merged or closed | 14 of the last 40 merged ones still say "Waiting for CI to finish" (8), "Waiting: reviewer agent approves" (2), "Waiting: main moved…" (2) or "The rules changed, checking again" (2) |
| 2 | **The check explains the rule engine, not the state** | "Rule 1 (Tests not passing) matches: if CI isn't green. Don't merge. It can't be merged yet. Line 1 (Tests not passing), from this server's minimum, which every repository's own rules are decided with." All of it means: tests are still running |
| 3 | **Approved ones still name the rule as if it were open** | Title "Can be merged: reviewer agent approves" after the approval |
| 4 | **Internal IDs on public pull requests** | "Approved by reviewer-a@l-…-s-… (through an access key made by …)" on every approved pull request |
| 5 | **"Waiting" hides who must act** | "Waiting: 1 person approves" and "Waiting: reviewer agent approves" look the same; only one needs a person |
| 6 | **"The rules changed" has no link to the pull request's page**, only to the home page | `holdOne` in `check_stale.go` posts it without one |
| 7 | **The same thing has several names** | CI/tests (137 texts say CI), launcher/connection (149 say launcher), "Agents page"/Team (36 texts name the old Agents page, tab or screen) |
| 8 | **The same error is written many ways** | 26 different sentences for "couldn't save"; "just now" in 224 texts |
| 9 | **Times and lengths differ by page** | "Mon Jan 2, 15:04", "2 Jan 15:04", "Jan 2, 15:04" and "15:04 UTC on 2 Jan"; "3.3 h" on the Report, "3 h 20 min" under Stuck |
| 10 | **Setting keys where people read** | Reverts end "(merge.auto_revert)", hand-off pull requests "(handoff.open_pull_request)" |
| 11 | **Email and the status issue speak to whoever runs the server** | "This server sends these alerts to the address in MERGEPACE_ALERT_EMAIL"; "no launcher can serve it. Check the Agents page." |
| 12 | **The plain-words test sees only pages of an almost empty repository** | "A Paths line can't be read" is a Needs-you title today and passes |
| 13 | **Agents' comments have no shared shape** | Approvals open three ways ("Approved through Mergepace on …", "… at …", "Approved … through Mergepace"); half of all comments are over 55 words, the longest 539, with test commands in the first lines |

## Before and after

| Where | Today | New |
| --- | --- | --- |
| Check text, tests running | Rule 1 (Tests not passing) matches: if CI isn't green. Don't merge. It can't be merged yet. … **Needs:** Waiting for tests to finish. | Tests are running on the latest commit. **Next:** nothing to do. |
| Check text, approved | No rule matches, so the default applies. Reviewer agent approves. Approved by reviewer-a@l-…-s-… (through an access key made by …). It can be merged now. | A reviewer agent approved it and tests passed. **Next:** nothing to do. Mergepace merges it. |
| Check text, main changed | main moved since this pull request's tests ran: commit abc123456789 changes the same folder internal/web, so its tests haven't run with them. | `main` has changed in `internal/web` since the tests ran. **Next:** update the branch, so tests run on both together. [Update branch] |
| Comment, agent stopped | A builder ended without a fix or an answer: no reason given. Next, Mergepace starts a builder on the strong tier for this review. | **An agent stopped without fixing this.** It gave no reason. **Next:** Mergepace starts a stronger agent. |
| Pull request opened for an agent | Mergepace opened this pull request for the builder that pushed this branch but couldn't open it (handoff.open_pull_request). | An agent finished this task but isn't allowed to open pull requests, so Mergepace opened it. **Next:** it needs the same checks and review as any other. |
| Revert | Opened by Mergepace because main's tests failed on this merge (merge.auto_revert). | Undoes #12, which broke `main`. **Next:** merge this to get `main` working again. |
| Flaky test, again | The test `X` (CI job `main`) failed and then passed again on the same commit `a3a3546`. Mergepace comments at most once a day. | `X` failed at random again, on `a3a3546`. **Next:** nothing new to do; this task is still open. |
| Status issue | Mergepace can't start an agent: no launcher can serve it. Check the Agents page. | No agent can start: no connection fits the waiting work. [Fix it on Team] |
| Notification | Changes asked on #42 by octo-reviewer. | octo-reviewer asked for changes on #42 in acme/app. |
| Notification | CI didn't run on #42: no job got a runner. | Tests didn't run on #42 in acme/app: no machine was free to run them. |
| Notification | You're back. Looser: resume new work / agents merge again. | Welcome back. New work is still paused in acme/app. Resume it when you're ready. |
| Notification | All 24 agent starts a day in acme/app are used up until 23 Dec 09:12 UTC. | acme/app used all 24 agent starts of the last 24 hours. More from 09:12 UTC. |
| Email subject | Mergepace: acme/app needs a look | Mergepace: tests failing on main in acme/app |
| Digest | Stuck now: 0 / Tasks ready: 4 / Agents seen: 3 / Main: tests passing | 12 merged, nothing needs you, main is green. |
| Needs you | A Paths line can't be read | Can't read #42's file list |
| Needs you | Sent back again and again | #42 failed review 4 times |
| Needs you | Waiting for something that isn't a task | #42 waits for an issue no agent can do |
| Work | #42 has as many agents working or starting as “Most agents at once” allows (3): the work waits for one of them to finish. | Waiting for a free agent: 3 of 3 are working. |
| Error | Couldn't save that. | Couldn't save the address. Nothing changed. Try again in 1 minute. |
| Error | Couldn't read the form. | Something was missing in what you sent. Reload the page and fill it in again. |
| Error | This address is for the pages. Pause or resume an agent on the repository's Agents page. | Pause or resume an agent on Team. |
| Timeline | Its files are in use by #41. | Waited for #41, which changes the same files. |
| Agent answer | Every free task touches files already in progress or waits for other tasks to be done first. Try again after the next merge. | Stop here: every free task waits for files or for another task. Mergepace starts you when one is free. |

## Build order

One pull request each, in this order. Wording only, unless it says otherwise: no status, conclusion, code, permission or recipient changes.

1. **Message package**: the type, the renderers, shared errors, one duration and one date format, the tests with a shrinking list, `/dev/messages`.
2. **Close the check** when a pull request is merged or closed, and link "rules changed" to its page (findings 1 and 6). Not wording only: strong reviewer.
3. **Check titles and text** (2, 3, 4, 5).
4. **Comments, issues, pull requests and the status issue** (10, 11).
5. **Notifications, email and digest** (11).
6. **Needs you, Stuck now and why work waits** (5, 12).
7. **Errors, old page names and old words** (7, 8), in three parts by area: Team and connections; Rules and the workspace pages; sign-in, account, setup, Settings and the terminal.
8. **Role texts for agents' comments** (13).

Each one updates the guide pages that quote its messages.

Tests that compare whole sentences change with them; tests of what a message decides don't.

## Non-goals

New kinds of messages, new places to send them, new settings, translations (whole sentences with named blanks make them possible later), log lines for whoever runs the server, and the website.

## Left to the builder

Whether the host shows a fold inside a check's text (if not, that part becomes a plain "For engineers" heading at the end); exact cut-offs when a real name makes a line too long (shorten the name, keep the state and the next step); the order of items in the gallery.

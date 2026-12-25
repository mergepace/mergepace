# Learning: Mergepace tries changes and keeps what helps (design, 2026-12-23)

Owner request (owner, 2026-12-23): "be ambitious and make the app self learning and improving constantly". Decided the same day: Mergepace tries changes inside limits an admin sets and undoes what doesn't help; each organization learns only from itself.

> This design amends the Principle "Facts decide; a model only explains and suggests" (AGENTS.md), the stats design ("Suggestions that act") and the recovery design ("Other uses of the helper"). Where they disagree with this file, this file wins for changes tried under **Try changes and keep what helps**. Everything outside that choice stays as it was.

## Problem

Mergepace names problems (the Report's rules, the improver, the helper's weekly suggestions) and makes three kinds of change itself. Nothing checks whether a change helped, so nothing is learned, and people still tune limits and instructions by hand.

**It works when** people stop doing that, and every kept change shows the numbers that earned it. **It fails if** main breaks more often, a change can't be traced, or luck is reported as a win.

## What a person sees

- **Rules, one question, "Apply suggestions":** *Ask me* (`ask`) · *Safe ones by itself* (`auto`, still the default) · *Try changes and keep what helps* (`try`). `suggestions.apply` exists today without a place on a page; this gives it one.
- Picking `try` asks once with "Looser:", and lists how far each number may move, already filled in. An admin can change those ranges there. Nobody is moved to `try` by an update.
- **Report, "What Mergepace learned"**, newest first (example numbers):
  - Trying: "Reviewers at once: 2 or 3. Day 5 of 14." with **Stop**.
  - Kept: "3 reviewers at once instead of 2. Reviews waited 18 min on the days it was on, 41 min on the others." with **Undo**.
  - Dropped: "New text for builders. No clear difference after 460 tasks. Not tried again before 23 March."
- **Pause everything** also stops a running trial.

## The loop

1. **Notice.** A Report rule, the helper or the improver names a problem and one change.
2. **Try.** At most one trial at a time in a repository.
3. **Compare** the change with no change over the same period.
4. **Decide** by the fixed arithmetic below, never by a model.
5. **Remember.** Every result is saved. A dropped or undone change isn't tried again there for 90 days.

A trial's value is laid over the saved setting or text and never written into it. It has an end time, so when Mergepace stops or can't read the trial, the saved value is in force. A kept change is saved like any other change of that setting, with history and Undo.

## What it learns

### 1. Numbers

| Number | Range offered | Goal |
| --- | --- | --- |
| Reviewers at once (`review_parallel`) | half to double the value in force | shorter wait for the reviewer agent |
| Most agents at once (`agents`, most) | half to double the value in force | shorter time from a task's start to merged |
| Most open pull requests per folder (`max_open_per_folder`) | 1 to 4 | shorter time from a task's start to merged |

- **Compared day by day.** For 14 UTC days, in 7 pairs, one day of each pair (picked at random) has the new value and the other has the old one. The amount of work changes from week to week, so before and after wouldn't be fair.
- The daily start budget, usage budgets, organization caps and locks always win over a trial.
- The three changes Mergepace already makes itself ("One pull request at a time", a task handed out first, folders with nothing open first) are measured the same way where they can be switched by day. One that can't be says "not measured".

### 2. Instructions

- **Half the starts get the added text and half don't**, picked from the start ID. A start that fixes a pull request gets the same side as the start that opened it. Runs Mergepace didn't start aren't counted.
- **A trial only adds a block.** It never changes or removes text an admin wrote: that stays a suggestion a person applies.
- **Builders first.** Planner text follows once Mergepace saves which planner run wrote each task: until then its results can't be told apart.
- **Never the reviewer's or the security reviewer's text.** It decides what gets approved, so it stays a suggestion.
- **Where the text came from decides who starts the trial:**
  - From the helper, which reads only Mergepace's own facts, the role texts and the admins' rules: Mergepace starts it.
  - From an agent that can read comments, issues or code (the improver, through `propose_change`): an admin presses **Try it** first. That text is outside text, and a comment must never steer agents.
- Added text about the code passes the fixed check in docs/design/prompts before it is tried (amended 2026-12-25).
- The goal is one of: tasks given back without a pull request, or pull requests with changes asked.

### 3. Lessons

- A problem of the same kind in 3 or more pull requests in 14 days becomes a candidate. Mergepace saves which files reviewers' blocking findings name, not what they say, so the first lessons come from fixed sentences: "Reviews often ask for changes in `internal/web`: run its tests before you push."
- A lesson is tried as an instruction. At most 10 are in force per role, and each is tried again after 90 days.

### 4. The product being built

- An improver's issue may carry one line, `Check: <number> should go down` (or `up`), with a number the Report already has.
- 14 days after its pull request is live, Mergepace compares those 14 days with the 14 before and shows the result to the next improver start and on the Report. Posting it on the issue follows the repository's choice about comments.
- This is before and after, so it is the weakest proof. It says "looks better" or "no clear change", never that the pull request caused it.
- It gives no task a shortcut: labels, reviews, merge rules and a person's approval stay as they are.

## When a change is kept

All of these, or it is dropped:

- **Enough data.** Numbers: at least 6 of the 7 pairs of days with work on both days. Instructions: at least 230 tasks on each side, within 60 days.
- **Big enough.** The goal is better by 20% or more (`stats.HeadlineChangePct`).
- **Not luck.** Less than a 5% chance of a difference this big with no real effect: for numbers, an exact test that swaps the two days of each pair; for instructions, a test of two shares. It is judged once, at the end.
- **Nothing got worse.** On the new side, against the old one: not 2 or more extra merges that broke main; not 2 or more extra merges undone within 7 days; changes asked not up by 20% or more; and tokens per merged pull request not up by 20% or more, when at least 70% of runs report them (below that, the result says tokens aren't known).

Merges are watched for 7 more days after a trial ends, for the undone count, before it is kept. A kept change is looked at again after 30 days, because about 1 in 20 changes that do nothing still pass by luck.

**A trial ends at once** when two merges made under the new side break main, an admin changes that setting or text, or a lock appears above it. The old value is back with the next decision.

**What 230 means:** it is what a fall from 37% to 25% of tasks given back needs for an 80% chance to be seen. From 37% to 30% needs about 630 on each side. A small repository mostly gets number trials and learns slowly; the page says how much more work it needs.

## Never

- Merge rules, approvals, required checks, permissions, budgets, the brake on merging, or the reviewer's and security reviewer's text.
- A model that decides what is tried on its own, kept or dropped.
- Code, titles, bodies, comments or logs sent to a model.
- One organization's results used for another.

## Settings

- `suggestions.apply` gains `try`. Order, strictest first: `ask`, `auto`, `try`; a value Mergepace can't read counts as `ask`. It can be locked, and a "stricter" lock lets lower levels only move towards `ask`.
- `suggestions.ranges`: for each number above, the fewest and the most a trial may use. A narrower range is stricter. A missing or unreadable range means that number isn't tried.
- `suggestions.try_orgs`, in the server's file only: the organizations that are offered `try`. Empty by default. It opens to everyone after one kept and one dropped trial on this repository, both checked by hand.

## Data

- `trials`: one row per trial: repository, what changes and to what, where it came from, goal, sides' seed, start, end, state (`trying`, `watching`, `kept`, `dropped`, `stopped`, `undone`), and the numbers it was decided on. One open row per repository.
- Each start keeps the version of the instructions it got, its trial and its side.
- New logic lives in `internal/learn`, which knows no server, page or vendor. `internal/web` only draws it and lays the value over the saved one.

## Ways considered

| Way | For | Against |
| --- | --- | --- |
| Compare side by side (picked) | fair, and undoes itself | needs enough work to judge |
| Change, then compare before and after | simple | busy and quiet weeks look like wins and losses; used only for part 4 |
| A model watches and tunes | flexible | can't be checked, and breaks "Facts decide" |

## Build order

1. The data it reads: usage on a real server (#516), flow facts in the suggestions, token reports, and the instructions each start got.
2. `internal/learn`: sides, comparison, decision. Tested on made-up histories, including many with no real effect.
3. Saving trials.
4. The settings, then the question on Rules.
5. The runner, with reviewers at once; then the other two numbers.
6. "What Mergepace learned" on the Report.
7. Instruction trials for builders, then lessons.
8. `Check:` lines.

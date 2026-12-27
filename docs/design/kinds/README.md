# Kinds of reviewers (design, 2026-12-25)

Owner request (owner, 2026-12-25): reviewers for security, databases, design, tests and more, each with its own skills and documents.

> This design adds to the launch design (roles and launchers), the merge rules and the prompts design. Builders use the same kinds: see [Kinds of builders](builders.md), which also names the setting `kinds`. One ready-made kind uses the app instead of reading the code: see [A reviewer that tries the app](tryit.md).

## Problem

Every pull request gets the same reviewer, which looks at everything a little. A merge rule can ask for two reviewers, but not for one that knows databases.

**It works when** a change to a migration is read by an agent told what to look for in migrations, and nobody had to ask.

**It fails if** every pull request waits for more reviews, one kind's approval stands in for another's, or a kind may do more than a reviewer may.

**Most pull requests need none.** Of 280 merged ones looked at on 2026-12-24, 246 (88%) had no change asked. So a kind starts from the files a change touches. An admin may pick every pull request for one, seeing first how many that is (owner, 2026-12-27).

## Decided (owner, 2026-12-25)

- Extra reviewers only on matching files. Each repository may pick "Every pull request" for a kind instead (owner, 2026-12-27).
- Ready-made: security, database, design, tests, and others worth having.
- Each kind's text fits the repository's code.
- Nothing depends on a language, a framework or a folder name (owner, 2026-12-27).
- A kind asks for changes with a tool of its own, so Mergepace knows which kind asked (owner, 2026-12-27).

## What a kind is

A name for a way to review. It is **not a role**: what it may do is what a reviewer may do, and nothing else.

| Part | Example: Database |
| --- | --- |
| Name | Database |
| Files (and labels) that call it | `**/migrations/**`, `**/*.sql` |
| What it looks for, at most 1,500 characters | "Locks on large tables. Can the old version still run beside it? Is there a way back?" |
| Size | strong |
| Skills and documents | those whose roles name it (`reviewer/database`) |
| Its approval | **Needed** (default) or **Advice only** |

One list, `kinds`, at every level. It adds up: a repository gets the workspace's kinds and its own, at most 8. A lower level can add a kind, or make one stricter. It can't take one away.

### Ready-made kinds

All off until an admin turns one on. Rules offers one when the saved file list shows a reason, and says it, with its own numbers (the ones in this document are examples): "Database: this repository has 200 migrations. It would have read 40 of the last 480 pull requests."

| Kind | Called by | Looks for |
| --- | --- | --- |
| Security | the repository's risky files | who may do it, secrets, outside text, failing closed |
| Database | migrations, SQL | locks, old and new version side by side, a way back, indexes |
| Design | templates, styles, screens | the design's own words and parts, phones, keyboard, contrast |
| Tests | test files | does it fail without the change, real time, order |
| API compatibility | API routes, schemas, public packages | what breaks for those who call it |
| Dependencies | the package manager's files | why it is needed, licence, known problems |
| Speed | files an admin names | reads in loops, work on a page's way |

### Which files, in any language (owner, 2026-12-27)

Mergepace holds no list of extensions, frameworks or folder names for kinds. "Called by" above says what the files are about, in words. Which files those are in this repository is found once, when an admin adds a kind:

1. **One of the team's own agents proposes them.** It reads the default branch and names patterns for the kind. Mergepace keeps only patterns that match files there, and shows each with its number of files.
2. **An admin accepts or changes the list.** Nothing is read by the kind before that. What an agent proposed never turns on or changes by itself.
3. **Or the admin picks "Every pull request"**, or a label. Neither needs a list. A kind called on every pull request ends early when nothing in it concerns the kind, and approves saying so.

Later, when new folders appear that no kind reads, an agent may propose an addition; it waits for an admin too. Asking an agent costs one run, and the panel says so first.

The role that already exists for security looks at what has **merged**. On screen it becomes "Security check after merging", so the two aren't mixed up.

## Who reviews what

1. The changed files are known. Mergepace picks the kinds that match. No model is asked.
2. The general reviewer reads the pull request as today, and is told which kinds also look, so it doesn't go deep there.
3. Each matching kind gets a run of its own, at the same time, with its text, its skills and documents, and only its files to start from. It may read the rest.

- **The same connections serve every kind.** The kind comes with `start_info`, so there is nothing new to connect. A kind that needs a strong agent waits for one and says so.
- Starts count in **Reviewers at once** and the daily starts, as any review does.
- **A file list that can't be read whole** (some hosts stop at 3,000) calls every needed kind (fail closed).
- **A small fix that calls three kinds** is the admin's sign that the files are too wide. Team shows, for each kind, how many pull requests it read and how many times it asked for a change in 30 days, and offers **Turn off** for one that found nothing in 50.

## Approving

- An approval says which kind it was given as. Mergepace knows it from the run's own start, never from what the agent says.
- A needed kind that matches must approve, **on top of** what the merge rule asks. So turning a kind on is always stricter. It never replaces a person, a count, or the general reviewer.
- One kind's approval never counts as another's, nor toward "two reviewers". The rule against approving your own work holds for each.
- The newest verdict of a kind counts for that kind. "Changes asked" from any needed kind holds the pull request until that kind lifts it.
- **How a kind asks for changes** (owner, 2026-12-27): with the tool `request_changes`, on the exact commit it read, with its findings. Every agent may write as one account, so a comment can't prove which kind wrote it; the tool takes the kind from the run's own start, as an approval does. Mergepace saves it, shows it on the check and starts a fixer, as for any review that asks for changes. Only the same kind's later approval, or a person's, lifts it. The general reviewer's approval doesn't.
- **After a new commit,** a kind is asked again only when its own files changed since it approved. Otherwise its approval stays, and the check says "Database: approved 4f2a91c, none of its files changed since". When Mergepace can't tell, it asks again. The general reviewer is asked again as today.
- **Advice only** writes what it found on the pull request and holds nothing.
- When no agent can do it (no strong connection, the budget is used up), the pull request waits and Needs you says why, with two buttons: connect one, or approve as a person. A person's approval counts for a kind.

On the check:

> - ✓ Reviewer: approved
> - ! Database: waiting for its review (2 of its files changed)

## Its text and the code

- "What it looks for" is an admin's text, or the ready-made one. Part 2 of the prompts design ("about this code") is worked out for the kind's own files.
- The helper may suggest a better text. As for every reviewer text, it waits for a person and is never tried by itself.
- Kinds never get a softer text by themselves, and no kind can be told to approve, skip or lower a rule: a save with a word the fixed check knows (the prompts design's step 5) asks the admin to look again.

## What a person sees

**Rules › Who reviews** gets one block, **Reviewers for some files**: a row for each kind that is on ("Database · 12 files · needed · 40 of the last 480"), and **Add one**, which lists the ready-made ones that fit this repository first. Adding is two presses: pick, then Turn on. Files, text and size are folded under **Change**.

**Turning one off, making it advice only, or taking files away is looser:** it asks "Looser:" first.

## Data

- `kinds`: a setting at levels, with `adds up` and locks as rules for agents have.
- A start, a review hand-out and an approval gain `kind` (empty: the general one). Approvals saved before stay general.
- References' `roles` accept `reviewer/<kind>`. `reviewer` still means all of them.

## Ways considered

| Way | For | Against |
| --- | --- | --- |
| A kind inside the reviewer role (picked) | Permissions, keys and launchers stay as they are; an approval can be asked for by kind | The merge decision gets one more thing to count |
| A role for each specialty | Clear names | Every role touches permissions, keys, the dispatcher and the pages, and people couldn't make their own |
| One reviewer with skills for some files | Cheapest | Nothing can require that a security look happened |
| One run that does every kind | Fewer runs | One agent's view, with everything in its head at once; one approval for all |

## Never

- A kind picked for a pull request by a model, by the pull request's text, or by its own agent. An agent may propose a kind's files; an admin decides.
- A kind that merges, changes rules, or approves work done under its own key.
- A kind on by default, or turned on by an update.

## Build order

1. `internal/reviewkinds`: the record, matching, the ready-made list, what an approval by kind covers. Facts in, answer out.
2. The setting at every level, its locks and "Looser:" lines.
3. Starts and hand-outs carry the kind; `start_info` gives its text, skills and documents.
4. Approvals carry the kind, and the merge decision asks for them (strong, two reviewers). Then `request_changes`, its hold and the fixer (strong).
5. Approvals that stay when none of the kind's files changed (strong).
6. Rules: the block, the offers and their numbers. Then the files an agent proposes, in place of the lists by extension.
7. Team: what each kind found, and the offer to turn one off.

Until step 4 a kind is advice only, so its findings can be looked at before anything waits for it.

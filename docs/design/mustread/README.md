# Must-read skills and documents (design, 2026-12-25)

Owner request (owner, 2026-12-25): an admin can make a skill or a document one that agents always get, at an exact version, at any level.

> This design adds to the projects design ("Rules for agents add up", "Skills: references agents follow", "Principles"). Where it says nothing, they hold.

## Problem

Skills and documents are offered in a list, and an agent decides whether to read them. An admin can't say "every builder reads this one", can't stay on one version when the source moves, and can't see whether an agent got it. Mergepace records reads, for the stats only; nothing uses them.

**It works when** an admin marks one, and a pull request built without it is noticed by itself.

**It fails if** agents read long text on every task for nothing, a workspace stops because a document can't be read, or a mark is taken for proof that the text was followed.

## Decided (owner, 2026-12-25)

- Each level chooses what happens when it wasn't received. It starts on **Send it back to the agent**.
- Any level can mark one. A lower level can add, never remove or unmark.

## What it is

A skill or document (a reference) gains three fields. No new list and no new setting.

| Field | Values | Default |
| --- | --- | --- |
| `must_read` | on, off | off |
| `version` | **Follow the source** (as today: a protected branch moves by itself, others wait for Accept) or **Stay on this one** | Follow |
| `files` | paths it is for, as in principles; empty is every task | empty |

Documents also gain `roles`, which only skills have today.

**When it wasn't received** is one choice for the level, not for each reference, with the names principles already use: **Warn** · **Send it back** (starts here) · **Block the merge**. The strictest of the levels above wins, as for a principle.

## How an agent gets it

- `start_info`, `next_task` and `claim_task` list it first, under `must_read`, with the version: "Read these before you start." The text comes through `get_reference`, as today. It isn't pasted into answers: the call is what shows it was received.
- A worker puts a must-read skill in place before the agent starts. That counts as received.
- `files` is matched with the task's Paths when it is handed out. When the pull request changes other files that bring in one more, the agent is told by `can_merge`, which names it; reading it then is enough.
- A reviewer gets the ones for its role, matched with the pull request's changed files.

**One version for one task.** The versions are saved with the claim. The builder and every reviewer of its pull request get those, also when the source moved since. A text still used by an open claim or pull request is kept, at most 3 versions of each; past that the oldest use moves to the newest version, and says so.

## What counts as received

A saved row: which reference, which version, which run or claim, when. It is written when `get_reference` answers with the whole text, or when a worker reports it in place. A folder counts when its `SKILL.md`, or its first document, was read.

`can_merge` and the merge check use it, for a pull request whose task an agent claimed through Mergepace:

- **Send it back:** the check says "Not received: Database guide (version 4f2a91c). **Next:** the agent reads it and checks its change." The builder is told, or a fixer is started, as for a principle that sends back. Once it was read and the agent called `can_merge` again, this line is met. No new commit is needed.
- **Block the merge:** the same, and only an admin can waive it, as for a principle.
- **Warn:** a line, nothing held.

It never holds a pull request when:
- a person opened it and no agent claimed its task;
- the work started before the mark, or before this version (it says "marked after this started");
- the document can't be read from its source and no saved text exists. An admin gets a Needs-you item in its place. **A document that is down never stops a team.** With saved text, that text is served.

**What it doesn't prove.** That an agent got the text, not that it followed it. The page and the docs say so in those words. Whether it was followed is the reviewer's work, and a principle can ask for it.

## Keep it small

One study (arXiv 2602.11988) found that long context files tended to lower success and raise cost by over 20%. So:

- At most **5** must-read for one role in one repository, over all levels, and **40,000 characters** in all. A save that would go over is refused, with the list and sizes. When a source grows past it, the newest version waits for Accept.
- Rules shows the size beside the mark, with its own numbers (these are examples): "About 2,300 tokens on every builder task", and with `files`, "on about 1 in 6 tasks", from the last 30 days.
- The rest stays offered, not pushed.

## What a person sees

**Rules › Rules for agents**, on each skill and document:

- One switch, **Agents must read this**, and under it, only when it is on: **For** (roles, files) and **Version** ("Follow the source" · "Stay on 4f2a91c").
- On one that stays: "A newer version is there. See what changed · Take it." Nothing moves until Take it.
- One set by a level above: "Must read, set by the workspace", with no switch.

**On a pull request** (the check, and its page on Work): one line for each, "✓ Read: Database guide 4f2a91c". This is the receipt: with the rules' version already kept on an approval, it says what the agent and its reviewer worked from.

**Taking a mark off, or moving from Block to Send back to Warn, is looser:** it asks "Looser:" first, and other admins get a Needs-you item, as for rules.

## Data

- `agent_references` gains `must_read`, `follow` and `files`; documents use the `roles` skills have.
- `reference_versions`: reference, version, text, size, last used. Holds what an open claim or pull request still needs.
- `reference_reads`: repository, claim or start, reference, version, when, how (read, or in place). Kept as long as claims are, and deleted with the repository's data. It replaces the event as the source for the stats.

## Ways considered

| Way | For | Against |
| --- | --- | --- |
| A mark on references, with a saved read (picked) | One idea for skills and documents; the versions, levels, locks and access rules exist | An agent that calls and ignores the text counts as having received it |
| Paste the text into the agent's instructions | Always there | Paid on every start, also when it doesn't fit the task; the instructions have a size limit |
| Ask the agent to confirm it read it | Simple | Proves nothing, and costs a step |

## Never

- Text from a task, an issue or a pull request made must-read.
- A private document's text or title sent to a public repository, marked or not.
- A must-read that changes a rule, a permission or the task: rules for agents win over it, as over any reference.

## Build order

1. `internal/mustread`: which ones a role and a set of files get, the limits, and what is missing. Facts in, answer out.
2. Storage: the three fields, versions kept while used, and reads. The stats move to it.
3. `start_info`, `next_task`, `claim_task` and `get_reference`: listed first, one version for a task.
4. `can_merge` and the check: the line and the three choices (strong: it can hold a merge).
5. Workers report skills in place.
6. Rules: the switch, version, size. Then the line on a pull request's page.

Steps 1 to 3 hold nothing: their numbers show how often agents read what they are given, before step 4 acts on it.

# Kinds of builders (design, 2026-12-25)

Owner request (owner, 2026-12-25): different kinds of builders, as for reviewers, each with its own skills and documents.

> This design adds to [Kinds of reviewers](README.md) and the prompts design. Where it says nothing, they hold.

## Problem

A builder that changes a migration gets the same text as one that changes a page. What a team knows about migrations reaches it only when a reviewer sends the work back.

**It works when** a builder knows, before it starts, what the reviewer for these files will look for.

**It fails if** tasks wait for the right kind of builder, or agents read text that doesn't fit their task.

## One kind, two halves

There is no second list. A kind ("Database") has its name and files once, and says something to each side:

| Half | What it does |
| --- | --- |
| **Builders are told** (new) | A text of at most 1,500 characters, and the kind's skills and documents, for tasks on its files |
| **Reviewers look for** (built first) | A review of its own, needed or advice only |

Turning a kind on turns on both. Each can be off alone. Off for builders is cheap to try: nothing waits for it either way.

One example, Database:

> **Builders are told:** "The old version still runs beside a migration: add first, remove in a later one. Say in the pull request how to go back."
> **Reviewers look for:** "Locks on large tables. Can the old version still run beside it? Is there a way back?"

## How a builder gets it

- **From the task's files.** `next_task` and `claim_task` match the task's Paths and labels, and give the kind's text with the task. The start itself doesn't change, so **any builder can take any task and nothing waits**. No model is asked.
- **More than one kind can match.** The builder gets each text, at most 3, in the list's order. This is rare: of this repository's last 62 merged changes, 27 touched database, page, API or dependency files, and 2 touched more than one of these.
- None matches: the task goes out as today.
- **Files added while working** (`add_files`) bring their kind's text in that answer.
- **A fixer** gets the text of every kind whose files the pull request changed, first the one that asked for changes.
- Skills and documents can name `builder/<kind>` in their roles. `builder` still means all of them. A must-read one for a kind is asked for only on its tasks.
- The kinds given are saved with the claim, so a later change to a kind doesn't change work under way.

## Which agent

Two choices on a kind, both starting on today's behaviour:

- **Size:** a kind may ask for at least a strong agent. It can raise a task's size, never lower it.
- **These agents first:** one of the team's connections, for example the one that can open a browser for page work. When it has a free place it gets the start. When it doesn't, any other takes the task. It is an order, not a condition, so a paused connection holds nothing.

## Ready-made

The seven of the reviewers' list, each with a text for builders. And two that only builders use, called by a label:

| Kind | Called by | Builders are told |
| --- | --- | --- |
| Bug fix | the platform's bug label | first a test that fails, then the smallest change that makes it pass |
| Clean-up | the team's label for it | nothing a user sees changes; show that lines only moved |

## Does it help

Team shows, for each kind, how many of its tasks were sent back, before and since it was on. Under 30 tasks on a side it says "Too few to tell yet", and never a percentage. A text is tried by itself only as the prompts design allows it for builders, and most repositories have too few tasks of one kind for that.

## What a person sees

The row on Rules › Who reviews moves to a block of its own, **Kinds of work**: "Database · 12 files · builders told · review needed". **Change** shows the two halves side by side.

## Data

- The setting is `kinds`, not `reviewer_kinds`, before the first one is saved. Its record gains `builders` (text, on or off, size, connection). An older record reads as reviewers only.
- A claim gains the kinds it was given.

## Never

- A task that waits for a kind.
- A kind picked by a model, or by a task's text. Files and labels only.
- A kind that lets a builder do more than a builder may.

## Ways considered

| Way | For | Against |
| --- | --- | --- |
| The same kinds, given with the task (picked) | One list, no new starts, nothing waits | An agent isn't trained for one thing; it is told |
| A separate list for builders | Free to differ | The same files typed twice, and the two sides drift apart |
| Builders started as one kind that take only its tasks | A true specialist | Idle specialists beside waiting tasks |

## Build order

1. The record's second half, the texts, and the setting's name (before Reviewer kinds 2 saves it).
2. The text and kinds with `next_task`, `claim_task`, `add_files` and fixes.
3. Skills and documents for `builder/<kind>`.
4. Size, and these agents first.
5. Rules: the block, with both halves.
6. Team: sent back before and since.

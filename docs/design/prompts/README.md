# Prompts that fit the code (design, 2026-12-25)

Owner request (owner, 2026-12-25): each agent's prompt adapts to the repository's code, starting now, and new kinds of builders and reviewers use the same thing later.

> This design amends the recovery design ("Other uses of the helper", Prompt suggestions) and builds on the learning design ("Instructions"). Where it says nothing, they hold.

## Problem

Every repository's builders and reviewers get the same text, apart from what an admin types. So each run works out the same things about the code again: where things are, where tests go, what reviews keep sending back.

**It works when** an agent knows these from its first minute and nobody had to type them.

**It fails if** text hidden in the code can steer an agent, prompts grow long, or a reviewer gets softer.

## Decided (owner, 2026-12-25)

- The helper reads **facts**: file names, languages, past findings. Only the workspace's own agent reads code.
- **Builder** text is tried by itself and kept only if it helps. **Reviewer** text waits for a person.
- A model writes **per repository**. The part **per task** is made from facts.

## What an agent is told

| Part | Who writes it | Changes |
| --- | --- | --- |
| 1. The role: permissions, claiming, approving | Mergepace (`internal/prompts`) | Never by a model |
| 2. About this code, from facts | Mergepace, in fixed sentences | With the code |
| 3. Rules for agents and the role's added text | Admins. A suggestion they apply, or a trial that was kept, is saved here | By a person, or a kept trial (builders only) |
| 4. This task: its files, tests beside them, recent merges, past findings | Mergepace, in fixed sentences (`internal/taskbrief`) | Each task |

If two parts disagree, part 1 wins, then part 3.

### Part 2: about this code

For builders and reviewers, at most 1,500 characters. Example:

> About this repository's code (facts Mergepace worked out from file names and past reviews; they change no rule):
> - Mostly Go, with HTML and SQL.
> - Most files are in `internal/web`, `internal/store` and `internal/route`.
> - Tests sit beside the code they test (`*_test.go`).
> - In the last 14 days, reviews asked for changes most often in `internal/web` (9 pull requests).

- Made from the saved file list of the main branch and the saved review findings. It reads nothing from the code host and asks no model, so every workspace has it, with or without a helper.
- No saved file list means no text, never a wait.
- A line with nothing true to say is left out.
- **Names are outside text.** A folder is named only when it holds plain letters, digits, `.`, `_`, `-` and `/`, at most 80 characters, and always as code. Others are left out.
- One setting, `prompts.about_code` (`on`, the default, or `off`), at every level.

### Part 4: this task

Builders have it today. A reviewer gets the same for the pull request handed to it: the changed files, tests beside them that didn't change, and past findings on those files. Never the pull request's title or text.

## Text a model writes

No new kind of text and no new store: both ways below exist and gain what they need to write about the code.

- **The helper's weekly prompt suggestion** also reads part 2's facts. Its added text for builders is tried under *Try changes and keep what helps*; anything else waits for a person.
- **The workspace's own agent** (the improver) reads the code and may send one text about it with `propose_change`. It read outside text, so **an admin presses Try it first, for builders too**: a comment in the code must never steer agents.
- **A fixed check decides what may be tried by itself.** Added text that names a command to run, a path that isn't in the repository, or approving, merging, permissions or secrets is never tried by itself: it waits for an admin, with the reason shown. A link or an invisible character is refused outright, as today.
- **Proof takes work.** A trial needs about 230 tasks on each side within 60 days. Most small repositories won't reach that, and the text then ends as not proven. An admin can apply it by hand at any time.

## What a person sees

Rules › Rules for agents gains one block, **What agents know about your code**: part 2 as it is sent now, with **Turn off** or **Turn on**. Suggestions and trials stay where they are, next to it. To change what it says, an admin writes in the role's own text, which wins.

## Never

- A model that writes the role text, or changes what an admin wrote.
- Code, titles, comments or logs sent to the helper.
- One workspace's facts or text used for another.

## Ways considered

| Way | For | Against |
| --- | --- | --- |
| Facts for everyone, model text through the suggestions that exist (picked) | Works with no helper, cheap, can be checked and undone | The model's part is slower to arrive |
| A model writes a prompt for every task | Most specific | A cost and a wait on every start, and nobody can check it |
| One long file in the repository | Simple | Goes out of date. One study (arXiv 2602.11988) found such files tended to lower success and raise cost by over 20% |

## Build order

1. `internal/repoprompt`: the facts and the sentences.
2. The setting, and part 2 in `start_info` for builders and reviewers.
3. The block on Rules.
4. The reviewer's brief.
5. The fixed check, and the facts in the helper's weekly case.
6. The improver's text about the code.

Steps 1 to 4 ask no model.

## Later, not here

New kinds of builders and reviewers (each gets its own part 2), skills that must be used, documents from Jira and Confluence, attachments.

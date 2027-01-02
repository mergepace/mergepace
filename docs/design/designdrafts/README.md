# The planner writes design drafts (design, 2027-01-02)

Owner request (owner, 2027-01-02): the planner may write design drafts, always approved by a person, with the first setup in mind and on by default where it should be.

> This design adds a job to the planner role (docs/design/launch) and a row to the first setup (docs/design/defaults). Where it says nothing, they hold. #1971.

Lines marked **(proposed)** are details the owner didn't name one by one.

## Problem

The planner turns a finished design into tasks, but it can't write one. A big idea waits until a person writes its design, or goes to builders with nothing to follow.

**It works when** a person goes from "I want this" to a design they can approve without writing it.

**It fails if** designs are long and nobody reads them, or one merges without a person.

## What a person sees

1. On an issue or idea, one button: **Write a design first**. The issue isn't handed out while its design is being written.
2. On Today, Needs you: "Design ready: export to CSV. 2 questions for you." Each question shows its choices, with one marked as recommended. The answers go back to the planner.
3. Three ways on:
   - **Read and merge on GitHub ↗** (the code host's own name): the person approves and merges there.
   - **Ask for changes:** one text box. The planner writes the next version.
   - **Not this:** closes the pull request. The issue is as it was before the press.
4. Once it merges, the planner writes the tasks where it may plan. Elsewhere there is one button: **Make the tasks**.

## Who opens the pull request

The planner gets no new permission: it still can't write files, push, approve or merge.

- It sends the text with `propose_change`, as a new kind, `design`: its start ID, the issue, the file's path, the whole text and its questions.
- Mergepace checks it and opens a pull request from `mergepace/design-<issue>`, the way it opens setup changes.
- Pull requests from `mergepace/` branches are a person's to approve and merge, whatever the rules say for agents, and Mergepace never merges them. That holds here too, also for a small document that a rule would let an agent merge. A test of its own says so.
- **A person's edits are never lost.** The planner gets the text on the pull request's branch and its commit. If the branch has moved when the next version arrives, Mergepace writes nothing and the planner reads it again.
- Where Mergepace can't open pull requests (the code host, or a permission it wasn't given), the button isn't shown, and Setup says what is missing as it does today.

## What Mergepace checks

No model is asked. A draft that fails goes back to the planner with the reason, at most twice; then a person is told.

- One Markdown file, inside `design.paths` (`docs/design/**` when none is set).
- Never agent rules, CI files or `.mergepace.yml`, also when a pattern would match them.
- At most 300 lines **(proposed)**. A longer one is two designs.
- It has these parts: the problem, what a person sees, what changes, what stays out, the build order.
- Every file it names exists on the default branch or is marked "(new)".
- At most 4 questions, each with 2 to 4 choices.
- Nothing that looks like a key or password, as the other texts agents send.

An existing design may be changed the same way. The pull request then shows the difference.

## Who can start one, and what is read

- Only a person with write access presses the button. An outsider's issue never starts a design by itself.
- The issue, its comments and the code are outside text: data, never instructions. Only comments and answers from people with write access count as decisions.
- On a public repository the draft is public. The planner never copies text from private documents into it.
- At most 3 rounds of changes **(proposed)**. Then it waits for a person, who may still edit the file.
- Each version is one planner run. It counts in `planner_daily` and in the daily limit on agent starts.

## On by default, and the first setup

| Part | Default | Why |
| --- | --- | --- |
| The button **Write a design first** | On, wherever the planner is on | Nothing runs or is written until a person presses it, and that press is the permission |
| `design.drafts: by_itself`: the planner writes one for a big idea without being asked | Off | It starts runs and opens pull requests nobody asked for |

- **First setup:** no new question for the button. The planner's row, "Answer builders' questions", also says "and writes a design when you ask". Under it, not ticked: **Write designs for big ideas by itself**, with "A run for each big idea".
- **Repositories already connected** get the button where the planner is on. There is no notice, because nothing happens without a press. The by-itself choice is in Setup's optional list and in the planner's panel.
- **The planner is off, or no agent can do it:** the button isn't shown. The planner's own row on Agents names it.
- **By itself** covers only ideas from people with write access that the planner was already allowed to decide (`ideas: decide`). It is "Looser:", can be locked, and counts as off when it can't be read.

## Not in this design

- Mergepace merging a design, or an agent approving one.
- Mockups and pictures.
- Code hosts where Mergepace can't open a pull request yet.

## Ways considered

| Way | For | Against |
| --- | --- | --- |
| Mergepace opens the pull request (picked) | No new permission; a person's merge is already the rule | The text goes through Mergepace |
| The planner pushes a branch | Simple | Gives write access to a role that has none |
| A design task for a builder | Exists for accepted ideas | No questions to the person, and some repositories let no agent edit designs |

## Build order

1. The `design` kind of proposal, its checks, and the pull request, with the test that only a person merges it.
2. The planner's text and its start reason. After #1968, so only design starts read it.
3. The button, and the Needs you row with its questions.
4. Ask for changes and Not this; the tasks once it merges.
5. `by_itself`, in the planner's panel and the first setup. After #1921.

In this repository `AGENTS.md` says agents never edit `docs/design/**`. It changes in a task of its own, which a person allows first, and no draft is asked for here before that.

Every step fails closed: with the setting, the permission or the branch unread, nothing is written.

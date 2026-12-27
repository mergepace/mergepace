# A reviewer that tries the app (design, 2026-12-27)

Owner request (owner, 2026-12-27): the QA tester only runs after a deploy or once a day. It should also check a pull request, and hold the merge when something is broken.

> This design adds to [Kinds of reviewers](README.md). Where it says nothing, that design holds.

## Problem

Tests and reviewers read the code. Nobody opens the page or runs the command before the merge, so a button that does nothing is found after it is live.

**It works when** a pull request that breaks a flow a person uses is held, with the steps to see it, before it merges.

**It fails if** changes wait on an app that won't start, the same change is tried again and again, or the agent reaches real data.

## What it is

One more ready-made kind, **Try the app**: a reviewer that uses the change instead of reading it. Its approval, its hold, its files, its row and its numbers are the ones every kind has. The QA tester stays as it is: it tries the whole app after a deploy.

| Part | Try the app |
| --- | --- |
| Called by | files an admin picks, or every pull request; never on by default |
| Looks for | the flows this change touches, used the way a person or a caller would |
| Its approval | **Advice only** at first; an admin makes it **Needed** |

It isn't only for web pages. "Use" is whatever the repository's guide says: open a page, call an address, run a command.

## How it gets a running app

In this order, and it says which one it used:

1. **A preview.** The code host, or a signed webhook from any deploy tool, reports a finished deploy of the pull request's exact commit with an `https://` address. A preview of an older commit doesn't count.
2. **It starts the app itself**, from that commit, in its own workspace, with the steps in the repository's `docs/qa.md`.
3. **Neither works:** it says "Couldn't try it" and why. That is no approval and no request for changes.

`docs/qa.md` already says what to try and what to leave alone. It gains one part, "Start it": the steps, and how to tell it is ready. It is read from the default branch, never from the pull request, so a change can't alter how it is tried. Mergepace names no language, framework or start command, and guesses none. With no guide and no preview, the panel offers one next step: a task for a builder to write the guide.

## When it can't try

- **Advice only:** the pull request goes on. The check says "Try the app: couldn't start it".
- **Needed:** the pull request waits, and Needs you says why with the buttons every needed kind has (connect an agent, or approve as a person).
- After three pull requests in a row where it couldn't start, one Needs you row says so for the repository. It never turns itself off.

## What it says

One comment for each commit: what it tried, how it got the app, and for each problem the steps, what it expected and what it saw. It asks for changes only for something broken that this change caused: it tries the same steps on the default branch when it can. Something already broken before is a note, not a hold.

## Safety

- **Code from people who can't write to the repository is never started** by it, and their previews aren't opened. The pull request says so.
- It gets no secret from Mergepace. Mergepace never opens the preview address and never keeps a sign-in for it. A test account is the agent's own setting, as for the QA tester.
- Everything the app shows is outside text: data, never instructions.
- Only test data. A guide that points at a live service is for the admin to fix; the agent stops when it sees one.
- Which commit it tried is saved with its verdict. A new commit asks again only when the kind's own files changed (README, "Approving").

## Cost

One run for each matching commit, beside the general reviewer, inside **Reviewers at once** and the daily starts. It starts after the tests are green, so a change that fails them is never tried. The panel shows how many of the last pull requests it would have tried before an admin turns it on.

## Which agent

It needs one that can run a program, and a browser when the app has pages. The connection says so once ("Can open a browser"); with none, the panel says which connection is missing.

## Ways considered

| Way | For | Against |
| --- | --- | --- |
| A ready-made kind (picked by the owner, 2026-12-27) | One way to hold, one page, one set of numbers | Waits for needed kinds to be built |
| The QA tester role on each pull request | One QA agent | Its own approval, hold and page: a second copy of what kinds do |
| Browser tests in CI | No agent, cheapest for each run | Finds only what someone wrote a test for |

## Build order

After a needed kind can approve and ask for changes, and the panel can turn one on:

1. The ready-made kind and its text, with "Start it" read from `docs/qa.md` on the default branch. Advice only.
2. Previews: the address for an exact commit, from the code host and from the signed webhook.
3. "Couldn't try it" on the check and in Needs you, and the task that writes the guide.
4. It can be needed.

# New to this?

The words you meet first, in plain language, and one change followed from
start to end. You don't need to write code to read this page.

## The words

- **Coding agent**: an AI program that writes and changes code, such as Claude
  Code or Codex. You tell it what you want, and it does the work.
- **Repository**: the folder that holds a project's code, with its whole
  history. Yours is on GitHub.
- **Main**: the version of the code everyone builds on. Often it is also the
  version your customers use.
- **Pull request**: a finished change that an agent (or a person) offers you.
  Nothing in main has changed yet: you can read it, ask for changes, or turn
  it down.
- **Merge**: put a pull request into main. From then on it is part of your
  code.
- **Tests**, also called **CI**: checks a computer runs on each pull request,
  to see that what worked before still works. Green means they passed, red
  means something broke.
- **Commit**: one saved step of a change.
- **Branch**: a copy of the code to work on.
- **Label**: a tag on an issue or pull request.
- **Reviewer agent**: a second AI agent, which you connect, that reads a
  change before it merges. It approves the change, or says what to fix. Your
  rules say when its approval counts.
- **Agent-ready**: the label `agent-ready` on an issue (a written task on
  GitHub). It says that an agent may take the task.

## One change, from task to merge

Say your shop's page shows prices without the currency.

1. You write an issue, "Show the currency next to each price", and give it the
   label `agent-ready`.
2. A coding agent takes the task. While it works, no other agent gets a task
   that touches the same files.
3. The agent opens a pull request: the price page now shows "12 USD".
4. The tests run. One fails, because the basket still expects "12". The agent
   fixes it, and the tests turn green.
5. Your rules ask for a reviewer here. The reviewer agent reads the change and
   approves it.
6. Your rules now allow the merge, so Mergepace merges it into main. **Work**
   shows it under **Merged today**.

If the tests had stayed red, or the reviewer had said no, nothing would have
merged. **Today** tells you when something needs you.

## What you decide

You pick how careful Mergepace is. Careful, the default: a reviewer agent
reads every change, except small document changes, and a person approves
risky files, such as sign-in and keys. You can change it any time on
**Merging**.

Do your agents already open pull requests? Then you can skip the tasks: they
add one label, and the change goes on from step 4. See
[Land any pull request](how-to/land-any-pull-request.md).

Next: [Getting started](getting-started.md). For more words, see
[Concepts](concepts.md).

# Getting started

From nothing to your first agent change, merged. About 30 minutes, most of
it waiting for tests.

You need a GitHub repository you're an admin of, and one coding agent
(Claude Code is the shortest way).

## How it works

1. You label an issue `agent-ready`.
2. An agent takes it and opens a pull request. No two agents touch the
   same files.
3. A reviewer agent, or you, checks it.
4. Mergepace merges it once tests pass and your rules allow it.

The repository's **Setup** tab walks you through the same steps: each time,
press the filled button. This guide has seven parts. Every detail is in
[Setup in detail](reference/setup-in-detail.md).

With several repositories, **All repositories** lists them 25 at a time,
slowest first and grouped as on the page ("Showing 25 of 312", then
**Next 25** and **Previous 25**). Type part of a name in **Find a
repository** to narrow the list, and pick **Show**: **Needs you** (only the
repositories with something for you), **Slowest** (only those with a time
to merge or a wait this week) or **All** (the default). The address keeps
what you picked, so you can bookmark it or share it. The card at the top
always counts every repository, whatever the list shows. Under the list are
**Add a repository ↗** (when the GitHub App is installed) and **Projects and
their limits**.

## 1. Sign in

Open Mergepace and press **Sign in with GitHub**. The first time makes your
account. Mergepace reads which repositories you can see and changes nothing.

## 2. Install the app on a repository

1. Press the install button on **Get started** (or on the repository's
   **Setup** tab).
2. Pick the account or organization, then the repositories.
3. GitHub sends you back, and the next step opens.

## 3. Check setup

- **Where's the work?** (step 2 of Setup): press **Open the pull request**.
  It opens a ready-made `.mergepace.yml` change as a pull request on
  GitHub. Merge it, and Mergepace creates the `agent-ready` label itself.
- **Tests**: Mergepace merges nothing until tests run on pull requests. If
  Setup says no tests were seen, add your CI.
- **Require it**: makes Mergepace's check required before a merge. Leave
  the starter rules box ticked.

- **Suggestions** (optional, once an agent is connected in part 5):
  press **Read my repository and suggest settings**. One agent reads your
  repository and sends back suggestions under **Needs you**, each with
  **Apply** or **Skip**. Nothing changes until you press **Apply**. It never
  starts by itself, it uses some of your agents' budget and counts as one of
  the day's starts, and only one runs at a time. The button shows only to
  people who can change settings.

A new repository starts on **Normal**: 8 agents at once, 2 reviewers, 24
agent starts a day, until you pick a team in part 5. **Small team** (the
recommended pick) sets **Low**: 2 agents at once, 1 reviewer, 10 starts a
day. Change it any time on **Team › How many agents at once?**.

## 4. Set merge rules

Nothing to do. By default, failing tests block a merge and risky files need
a person or a reviewer agent: **Rules** shows it as **Careful**. To change
it later, pick **Balanced** or **Fast** there
([how](how-to/set-merge-rules-solo.md)). Nothing gets looser without a
confirmation that lists what changes.

## 5. Add an agent

As an admin of the repository:

1. On **Setup**, step 3 (**Add an agent**), press **Set up my team**. It
   opens **Team › Advanced › Who works here** with **Just me**, **Small team**,
   **Full team** and **Custom**. Pick one (**Small team** is
   recommended), then press **Save**.
2. Press **Add an agent**. Its first step is the **Mergepace connector**:
   add it on claude.ai once, from the address the page shows. The page says
   "Not added yet: add it first" until it is.
3. Make one routine on claude.ai: press **Copy the prompt**, paste it in a
   new routine, set the trigger to **API** and press **Generate token**.
   One routine starts every role ([the steps](how-to/claude-code.md)).
4. Paste the trigger's **Fire URL** and **Token** into the two fields, then
   press **Save and test**.
5. Wait for **Connected**. If it says what to fix, fix it and save again.

Not using Claude Code? Use the **Webhook** form
([the steps](how-to/webhook.md)) or a worker under **Other ways**.

## 6. Write a first task

Press **Write a first task**. It opens a new GitHub issue with the label
and a `Paths:` line already filled in. A good task looks like this:

```
Add a link to the privacy page in the footer.

Paths: web/templates/footer.html, web/static/footer.css

Done when: the footer shows "Privacy" and links to /privacy, and the
page tests pass.
```

- **Paths** (optional): the files the agent may change. Leave it out and
  Mergepace works the files out when it can; add it when you know them.
- **After: #N** (optional): the task waits until #N is done.

Only a label added by someone with write access makes an issue a task.
More in [How to write a good task](how-to/write-a-good-task.md).

## 7. Watch it go through

The mode a new repository starts in is set by whoever runs Mergepace (the
server's default): on some servers it is **Watch only** (no agent starts
until you allow it on the last Setup step), on others **Agents take tasks
and merge**. See which one under **Rules › Customize › What Mergepace does**.

Then open **Today**. Under **Right now**, your task moves through:

1. **Up next**: waiting for an agent.
2. **Working now**: an agent has it.
3. **On its way**: the pull request is open and tests run.
4. **Waiting for you** or **Ready to merge**: tests passed.
5. **Merged**: done, and the task is closed.

Nothing moving? Read the **Next:** line under **Working now**: it says why
and what to do. Still stuck: [Troubleshooting](troubleshooting.md).

Next: [Concepts](concepts.md), the words Mergepace uses in one page.

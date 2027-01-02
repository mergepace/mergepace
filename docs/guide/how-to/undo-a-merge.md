# How to undo a merge

## Undo a merge Mergepace made or allowed

1. On Mergepace, open the merged change's task page (its card under
   **Merged today** on **Work**, or **Why** on Today and in its
   notifications) and press **Undo this merge**. The task page asks first, where you
   pressed it: "Undo #N? Mergepace asks GitHub to open a pull request that
   reverts it. It goes through the merge rules like any change." A "#N was
   merged" notification for a merge Mergepace made or allowed has **Undo this merge**
   too; it opens a page that asks the same (`/r/<owner>/<repo>/undo/<number>`,
   which links back with **Why it merged**).
2. Press **Undo this merge**, or **Cancel** to leave it.

GitHub opens a pull request that reverts the merge: GitHub writes the
revert, Mergepace writes no code. The page then names that pull request
with a link. Its title is "Revert #N: <title>", and its body says which
merge it undoes, who merged it (Mergepace or the agent), when, under
which rule, and who pressed the button. Where label writes are on (`tasks.create_label: true`
in `.mergepace.yml`), it also gets the `mergepace-revert` label.

The revert is a normal pull request: the merge rules apply to it like any
change (a revert of a risky file still needs what risky files need).

- **Who can press it:** admins and people with write access to the
  repository, checked with GitHub when you press it. People with read
  access see the page without the button. Once a revert is open, the
  task page says "Undone: #N reverts it" with a link instead.
- **Which merges:** merges Mergepace made, and merges an agent made after
  Mergepace said yes to it (can_merge). The page names who merged it. An
  agent's merge is offered only while Mergepace still keeps the yes it gave
  on that merge; once that answer is no longer kept, the page says so and
  offers nothing. For a merge a person made on GitHub, or an agent made
  without Mergepace's yes, the page says so in one sentence, with a link:
  revert it on GitHub (below).
- **The task it closed:** once the revert is open, the page links to the
  task the merged change closed, on its tracker (the issue on GitHub). If
  the work still needs doing, open the task again there: Mergepace doesn't
  reopen it. Where Mergepace doesn't know which task the change closed,
  the page says nothing about one.
- **Pressing twice** opens one revert: the second press leads to the
  first one.

## Undo by itself

Set **Undo the merge?** to **Mergepace opens a pull request that undoes it** (**Merging › A merge
breaks main**, or `merge.auto_revert: true` in `.mergepace.yml`) and Mergepace
opens the revert for you when a merge it made breaks main. It's off unless
you turn it on, because it writes to your repository.

Within a minute of main's tests failing, Mergepace asks GitHub to revert
the merge, the same way **Undo this merge** does, only when all of these
hold:

- the failing commit is the merge of a pull request Mergepace merged;
- main's tests passed on the commit before it;
- it is the newest merge, and nobody merged anything after it;
- it wasn't undone before.

The revert's body says which merge it undoes, when Mergepace merged it and
under which rule, then "Opened by Mergepace because main's tests failed on
this merge (merge.auto_revert)." It gets the `mergepace-revert` label where
label writes are on, and goes through the merge rules like any change.
Everyone with write access gets a notification: "Mergepace undid #N: it
broke main. Revert: #M." The merge's **Undo this merge** page then links to
that revert.

While tests fail on main, nothing else merges, but this revert does: it
counts as the fix for main, so red main and a stop after a bad merge don't
hold it. It still needs what the merge rules ask (tests pass, reviews,
risky files). Only the revert Mergepace opened by itself counts; a revert
opened with **Undo this merge** or on GitHub waits like any other pull
request.

Meanwhile the task to fix main is called "Fix #N: it broke main" and
links the revert. It goes first to the agent that made #N (any later run
of the same agent name), so the agent that knows the change fixes it. If
that agent doesn't ask for work within a claim's length (2 hours unless
you changed it) after the revert opened, the first agent that asks gets
it.

Mergepace never opens two reverts of one merge, even when GitHub sends the
same event twice, Mergepace restarts, or several Mergepace servers run.
When it opens nothing (a person merged it or merged after it, main was
already failing, GitHub can't revert it, or something couldn't be read),
it records why and leaves the merge as it is: undo it with **Undo this
merge** or on GitHub if you still want to.

## Revert it on GitHub

For a merge made without Mergepace's yes, or when the page says it can't
undo it:

1. Open the merged pull request on GitHub.
2. Press **Revert**. GitHub opens a new pull request that undoes the change.
3. Merge that pull request. Mergepace sees it as a normal pull request and
   applies the usual merge rules to it.

Mergepace offers Undo only for a merge it saw in this repository: if a new
repository took an old one's name, merges from before it was created are not
its own, and a page that is still reading when the repository was created
offers nothing yet.

Before you revert, pause everything (see
[How to pause everything](pause-everything.md)) if an agent might start
work on top of the change while you do it. Resume once main is green again.

`revert.enabled` and `revert.max_age_minutes` in `.mergepace.yml` are
read but not used (see the [settings file](../reference/settings-file.md#revert)),
so setting them changes nothing: use `merge.auto_revert` ([Undo by
itself](#undo-by-itself)).

Next: [How to handle tests failing on main](fix-main-when-tests-fail.md).

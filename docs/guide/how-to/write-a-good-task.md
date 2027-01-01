# How to write a good task

An agent works from the issue alone. Write it so it can finish without
asking you anything.

## The parts

- **Title**: what changes, in a few words. "Add a privacy link to the footer".
- **Body**: what to do and why, in plain words. Link to the design or
  mockup if one exists.
- **`Paths:`** (optional): the files and folders the agent may change,
  separated by commas. Leave it out and, when a planner can start,
  Mergepace works the files out for you. Use the narrowest list you can. A broad glob makes
  the task wait for other agents' work. Each entry must name a folder or a
  file: entries made only of wildcards (`**`, `*`, `**/*`) are ignored.
  An entry is ignored too if it starts with `/`, has `..`, or holds a
  backtick, a tab or line break, or an invisible character (such as a
  zero-width space or a right-to-left mark). Spaces and accents are fine.
  An entry that starts with words and names a path later (like "and their
  _test.go files") holds the task until the issue is corrected: write each
  file or folder as its own entry. Such a task shows under **Needs you**
  on Today, with the entry to correct and what to change. A note on the
  `Paths:` line itself goes in round brackets, like `a.go (new)`: one in
  square brackets (`a.go [moved]`) holds the task too, because `[ ]` is a
  wildcard in paths.
  Put notes about the Paths (what you added or dropped, and why) on their
  own line, such as "Scope added: docs/x.md (why)", not as another `Paths:`
  line. A later plain `Paths:` line replaces the first one; a bulleted line
  that starts "Paths: added", "removed", "now", "also", "dropped" or "moved"
  is read as a note and changes nothing. With two `Paths:` lines only the
  last one counts, and the task's card says "Two Paths lines: only the last
  one counts." `Path:` is read as `Paths:`, and a file name your tracker
  turned into a link (`[docs/a.md](link)`) is read as the name.
- **`Done when:`**: the check that tells the agent it's finished, such as
  "the page tests pass and the footer shows the link".
- **`After: #N`** (optional): wait until issue or pull request N is done.
  Name several on one line, like `After: #31, #40`. Start the line with a
  number. Every `#N` on the line counts, even after other words, so
  `After: #31 (holds a.go), #40` waits for both. Only numbers inside
  brackets are left out: put remarks there, like `(see #12)`.
  Write the tasks the way they show on the page: `#31`, `owner/name#31`, a
  pasted link to the issue, `[#31](link)`, a word before the number (`After:
  issue #31`), a list of them under `After:`, or a task-list line
  (`- [ ] After: #31`). If an `After:` line has words but no task Mergepace can
  read, the task isn't handed out: it shows under **Needs you** with the line to correct, so it never goes out before the work it needs.
  `After:` with nothing after it waits for nothing.

## The branch name

Mergepace names the branch for you: `<type>/<issue number>-<title>`, for
example `fix/3331-approved-prs-unmerged`. The type is `fix` when the title
starts with "Bug:" (`docs` for "Bug: docs wrong") or has no prefix and the
`bug` label, `docs` for "Docs:", the `documentation` label (when the title has
no prefix) or a docs-only task, `test` when the files are only tests, `ci` when they are
only CI files, `chore` for "Polish:", and `feat` for everything else. The
title part is the title without its "Bug:", "Polish:", "Idea:", "Docs:" or
type start (`feat:`, `fix(web):`), in lower case letters, digits and dashes, cut
between words at 24 characters, and never ending in a word like "and" or "the".
A title that starts with a type (`feat:`, `fix:`, `docs:`, `test:`, `ci:`,
`chore:`) gives that type to the branch, once. A task that already has a branch
keeps it.

If a branch with that name was left by an earlier run and has no pull request,
Mergepace passes over it and uses `<branch>-2`, then `-3`, and so on.

To name branches your own way, open the repository's **Merging** page, then **For engineers**, and under
**Changed less often** open **Branch name** and **Branch types** (admins only). It shows an example built from
one of your open tasks, and a pattern that can't be used is refused with the
reason. **Use the server's value** puts it back. Or set `agents.branch_name` (for example
`{issue}-{slug}` or `users/bot/{type}-{issue}`) and, to choose the type from a
label or a title start, `agents.branch_types` (for example
`enhancement: feat` or `"Polish:": style`). See
[the settings file](../reference/settings-file.md#agents).

## Size it

A task should fit in one pull request that a reviewer can read in one
sitting. If it touches many areas, split it into several issues and give
the later ones an `After:` line.

## Pick the files honestly

`Paths:` is optional. Leave it out and, when a planner agent is
connected and the planner is set to "questions and plans" or higher,
Mergepace holds the task for up to an hour and works the files out
("Working out files…" in Up next). Otherwise the task goes to a builder
with no file list, and Today says so. A change for a task with no file list
is never held for touching files outside it: there is nothing to be outside of.

Write `Paths:` yourself when you already know the files, or when the task
must stay off certain areas: a task with files you typed or picked is
never changed, and the line is how two agents are kept off the same
file. In Add a task, the files box says "Optional: we'll work it out"
when a planner can do it.

## What "Needs a look" means

On Today, a task in Up next that has a fixable problem shows one line
under it: "Needs a look: After #999 doesn't exist". It also names a
`Paths:` entry that matches no file (add "(new)" after it if the task
creates it) and a task with no "Done when" checklist. A very long task
for few files shows "Worth a look" instead: it still runs, but think
about splitting it. "Worth a look" also names the test file of a
listed source file that exists but isn't in Paths (`a/b_test.go` when
Paths has `a/b.go`): add it, or list another test file in the same
folder, so the agent doesn't stop to ask. A task with no `Paths:` line shows suggested files
(the files its text names, plus files that usually change with them in
the repository's recent merges) rather than a warning. These lines only tell you; nothing about the
task changes.

## Things to avoid

- Asking for a decision in the middle ("choose the best colour"). An
  agent stops and asks you with a comment that starts "Question:", and the
  task waits for your answer.
- Two tasks that change the same file at once. Put one after the other
  with `After:`.
- Leaving edits to people without write access. Once a task is labelled,
  an edit by someone without write access holds it until a maintainer
  reads it and presses **Accept** on the task's page, removes the task
  label and adds it back, or edits the text themselves
  ([Tasks](../../tasks.md#when-a-task-is-edited-after-it-was-labelled)).

Next: [Concepts](../concepts.md), or go back to
[Getting started](../getting-started.md).

# How to choose what happens when work gets stuck

Mergepace's rules already catch most stuck work and fix what they safely can.
When that didn't help, or something stays stuck for 30 minutes, Mergepace can
look into it once for the whole repository and tell you the cause and the one
button to press. This page is where you choose how.

## What happens, in order

1. **Rules.** Mergepace's own rules name what is stuck and try their usual
   fix. Always on, free.
2. **Recovery.** If work is stuck for longer than **Stuck means** says,
   Mergepace asks a helper what is wrong and what to do first, checks the answer
   against its own facts, and then tells you or does one safe step, as your
   mode says. Every stuck item counts, from when it got stuck:
   main failing, a pull request waiting for a review, a quiet claim, and the
   rest. The helper only sees what kind of thing is stuck, its number and for
   how long, never titles, text or names. Many stuck things with one cause
   make one check. After a check, only something newly stuck starts the
   next one: something that clears never does.
   Some things only a person can clear: a question waiting for an answer, a
   task whose files can't be read (**Correct the files of** and the task), an issue or pull request that is already
   done. When one of those is all that is newly stuck, it goes straight to
   **Needs you** with Mergepace's own words, every time. No helper is asked
   and no check is counted. When it comes with something else newly stuck,
   the helper looks at the rest as usual. A question waiting for an answer
   counts once Mergepace reads it: at once when the question label is
   added or taken off, or when an issue carrying it gets a comment, is
   closed, reopened, deleted or moved; at most once a minute on any other
   change to an issue, or a comment on an issue that is a question or was
   one when Mergepace last read them (comments on other issues count only
   while Mergepace has no list for the repository yet, after a start, or a
   read that failed; pull requests never count); and when someone opens
   the repository. Mergepace never reads questions on a timer for
   this, and what it read last counts until the next read. When one of
   several task sources can't be read, its own last questions count and
   the others' new ones do too.
3. **You.** When recovery may not act, can't tell, or its step didn't help,
   you get the cause and one button.

## Choose what happens

The repository's **Merging** page shows the choice in force on **Work gets
stuck**, under **When something goes wrong**. To change it:

1. Open that row (or, for every repository in a workspace, **Work gets stuck**
   on its **Defaults** page, under **When something goes wrong**).
2. Pick one:
   - **Tell me** (the default): Mergepace says what is stuck, why, and the
     one button. It does nothing for you.
   - **Fix what's safe, then tell me**: Mergepace does one safe thing from a
     fixed list, then tells you what it did and whether it helped. Before it
     saves, Mergepace shows what gets looser: *Mergepace may hand out tasks
     again, pause a connection, update a branch, run checks again, end a dead
     claim and start one extra fixer without asking you.* Press **Let it do
     more** to go on, or keep what you have.
   - **Nothing**: rules only, as before.

It never merges, approves, closes, comments, pushes, or changes a setting, a
rule, a limit or a permission, whatever you pick.

## What you see

When Mergepace tells you, the repository's **Today** shows one item under
**Needs you**:

- the cause in quotes, labelled **Suggested by** the model or agent that
  worked it out (or what Mergepace did, with rules only). It is a
  suggestion, never a fact Mergepace acts on;
- **What Mergepace did**, when it took a safe step;
- one button: the fix (for example **Hand it out again**, or the stuck pull
  request), or **Undo** when Mergepace paused a connection (admins only);
- when something only a person can clear is stuck, the line saying so.
  A cause the helper gave earlier stays, as long as what it was about is
  still stuck;
- **Why**: what was stuck, and the answer it got.

The item stays while the things it is about are still stuck, even if something
else gets stuck meanwhile. It goes once one of them clears, and after a day at most.

The repository's admins also get a notification, even in away mode. If your
server has an alert address, it gets one email for each stuck thing, once;
several that come within 10 minutes arrive in one email
([Email](../../email.md#alert-emails)).

### Whose turn it is on a change

Every open change says whose turn it is, on Today, on Work and on its own
page, in the same words. Three cases are a person's turn, and none of them
is called "Next to merge" or "Ready to merge":

- **Green, but it names no task that an agent took.** Mergepace doesn't
  merge it by itself. Press **Merge it on GitHub**, or write "Part of #N" or
  "Fixes #N" for its task in the description and Mergepace takes it from
  there. On Work its card says "Names no task, so Mergepace won't merge it."
- **A reviewer asked for changes** on a pull request a person opened, and no
  agent is coming. It says "Yours: the reviewer asks you to …" with
  **See it**.
- **Tests fail** and no agent is coming to fix them. It says "Yours: …" with
  **See it**.

What may merge doesn't change.

## Who works it out

**AI helper**, on the repository's **Agents** page, chooses what writes the
cause:

- **None, only the rules**: no model. The message is Mergepace's own words. Always
  there, and the default on a server with no hosted model.
- **Mergepace's** (the hosted model): shown only when your server has one and your plan has
  checks left this month. It says how many checks a month your plan has. On a
  server with a hosted model it is the default, unless you pick another.
- **Your own model key**: one for each key you added (below). Mergepace calls
  your provider directly, and your provider bills you. The Stuck line then
  says **Suggested by your model key**. A key is used, and its checks
  counted, only for the repositories of the organization that added it. If
  the key chosen was removed, **AI helper** shows **None, only the rules**, and
  stuck work is told in Mergepace's own words until you pick another.
- **Your own agent**: one of your agent connections, started for one
  question; it answers once with `recovery_answer`. Set it in the
  [settings file](../reference/settings-file.md#recovery)
  (`recovery.helper: agent`). A connection is started, and its checks
  counted, only for the repositories of the organization it belongs to
  (set at the organization, one of its groups, or the repository
  itself). One saved before Mergepace kept repository IDs isn't used: set
  it up again on the **Agents** page.

When no helper can answer (a key that fails, no checks left, an answer that
doesn't fit), Mergepace tells you in its own words, so stuck work is still
reported.

### Checks on the hosted service

Each answer from a model is one **check**. **Free** has no hosted model
checks. Paid plans include a monthly number of hosted checks; the choice
above shows yours. When the hosted model has no checks left for your
organization (none in your plan, or this month's used up), Mergepace uses
your own model key if you added one, counted against that key's own **Most
checks a month**. With no key, or that key's month used up too, it uses
rules only and says why. The **AI helper** row shows the helper Mergepace would use now, and the Stuck line names the helper that wrote it. A self-hosted server sets its own number: see
[Hosting](../../hosting.md#the-servers-own-model-for-recovery).

## What the helper sees, and never sees

It sees a short case of Mergepace's own facts: what is stuck (kinds and
numbers) and since when, holds and tries used, how recent runs ended and how
long they took, whether main is green or red, connections by kind and number,
and the safe steps that apply now.

It never sees titles or text of issues, pull requests or commits, comments,
review text, CI logs, file contents, names of people, email addresses or
secrets. So nothing hidden in outside text can steer it.

## Add a model key

1. In **Agents › AI helper**, press **Use my own model key**, or open
   `/w/<organization>/model-key`.
2. Choose the provider (Anthropic, OpenAI, Groq, or Other), type the model's
   name as your provider writes it and paste the key. Leave **API address**
   empty for the named providers; for **Other (chat-completions API)** it is
   required.
3. Press **Test and save**. Mergepace makes one small test call first. If it
   fails, nothing is saved, and the message says what to fix (for a refused
   key: copy it again from your provider's page).

The key is sealed and never shown again. You see only **Key ending …abcd**.
Mergepace opens it only for each question it asks, and never logs it.
To replace a key, **Remove** it and add the new one. Only the organization's
admins can add or remove keys. Details: [Model connections](../reference/model-connections.md).

## Advanced numbers

- **Stuck means** (under **Changed less often** in **Work gets stuck**): how long something stays stuck before Mergepace looks
  into it (10 minutes to 24 hours; the default is 30 minutes). It looks at
  that time even if nothing else happens in the repository.
- **Most safe steps a day** (same place): for each repository (1 to 50; the default is 10).
- **Times the AI helper may be asked** (under **Changed less often** in **AI helper**):
  checks a month, for each model key (the default is 300). When it is
  reached, Mergepace uses rules only until the month ends and tells the admins
  once, in their notifications.

Each can be set for the organization, a group or a repository below it, and
a level above can lock or limit it, as for any rule.

## What else the helper may do

The same helper can also suggest things outside stuck work. **Agents › AI
helper** shows which, under **Changed less often** (**What it may be used
for**). Whoever runs the server sets them, each with one switch in the settings
file under [`helper_uses`](../reference/settings-file.md#helper_uses), and all
are on once a helper works things out for you. With **None, only the rules**, none of them
runs.

- **Token report**: once a week, up to 3 changes to a setting or to what a
  role is told, with the numbers behind each.
- **Task files**: the files a task will probably touch, for a task with no
  Paths line whose text names no file. They show on the task's row under
  **Up next**: **Use these** or **Skip**.
- **Approver summary**: up to five short lines for the person who must
  approve a pull request, under **What to look at** on its **Needs you** item
  and on the task's page. Made once for each new push, in the background, so
  they can take a few minutes to show.
- **Prompt suggestions**: once a week, up to 2 changes to what a role is told
  or to one of this repository's rules for agents. They show under
  **Suggested edits** on **Knowledge**, under **Add a house rule**, each with the text
  now, the new text and the numbers behind it. Only an admin can press
  **Apply** or **Skip**. A change to a text that is there already shows what
  gets looser first.

Each one is only a suggestion. Nothing changes until a person presses
**Apply** (or **Use these**); Mergepace never applies one itself, even with
`suggestions.apply: auto`. **Skip** drops it. One exception: only where an
admin picked `suggestions.apply: try`, Mergepace may try a prompt suggestion
that only adds text for builders. It gives the text to half of the builder
starts and keeps it only if the numbers show it helped; anything else stays a
suggestion, and the reviewers' text is never tried. The helper sees only
Mergepace's own numbers and file paths, never the text of issues, pull
requests, comments or code. For prompt suggestions it also reads what each
role is told and this repository's rules for agents. To stop one, whoever runs the server turns its
switch off: it stays off even if you change the helper later. To stop them all,
pick **None, only the rules**.

## The Stuck line

Where stuck work shows, the line reads like this:

> Stuck. Suggested by the hosted model: "Main is red because a flaky test
> failed twice." Mergepace did: updated PR #12. Already tried: update_branch
> PR #12.

- **Suggested by …** is the helper's words, in quotes, cut at 300 characters.
  It is text, never a fact, and makes no links.
- **Mergepace did: …** appears only when a safe step ran.
- **Already tried: …** appears when the same thing is back. Mergepace never
  repeats a step on the same condition.

## The safe steps

Each is something a person with write access can already do with a button.
It runs through that button's own checks, and Mergepace checks the facts
again just before. In Fix, a step runs only when the helper is sure; a less
sure answer tells you instead.

| Step | What it does | Limit |
|---|---|---|
| `hand_out_again` | Hands a set-aside task out again | Once per task a day |
| `pause_connection` | Pauses a connection whose last 3 runs ended at once or never called in | Once per connection; you resume it |
| `update_branch` | Brings a pull request that is red only because it is behind up to date | Once per head; only where branch updates are on |
| `run_again` | Runs a cancelled or unfinished check again | Once per head |
| `start_fixer` | Starts one fixer, using one of the pull request's remaining tries | Once per head a day; never adds a try |
| `recheck_merge` | Checks a green, approved pull request's merge again | Once per head |
| `ask_person` | Tells you and does nothing | Always |

**Never done, whatever the helper says or the mode:** merge, approve, close,
comment, push, edit a task or issue, change a setting, rule, limit or
permission, resume a paused connection, end a merge stop, or delete anything.

## Turn it off

Pick **Nothing** under **Work gets stuck**: rules only. To keep recovery
without a model, pick **None, only the rules** in **AI helper**. To stop only
the actions, pick **Tell me**.

See also: [Model connections](../reference/model-connections.md),
[the settings file](../reference/settings-file.md#recovery),
[Troubleshooting](../troubleshooting.md).

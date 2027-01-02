# Tasks Mergepace makes itself

Most tasks are issues people label for agents. Mergepace also makes a few
tasks itself, from facts it already reads from your code host. No AI decides
anything: each task follows a fixed rule. Builders get them like any other task,
through `next_task`.

| Task | When | Who gets it |
|---|---|---|
| Fix the failing run on main (`mergepace:fix-main`), titled with the run, such as `Fix "ci" on main` | A run fails on the default branch | The first builder that asks, before any other task |
| Docs for #N (`mergepace:docs-N`) | A pull request merged with changes to watched files and none to the docs | Any builder, light ones included, after every other task |
| Release notes since a date (`mergepace:release-notes`) | Weekly, or every N merges | Any builder, light ones included, after every other task |

A builder's pull request for one of these says `Fixes mergepace:docs-12` (or
the task's own name) in its description. While it is open, no one else gets the
task. When it merges, the task is done.

## From Linear, Jira, ClickUp or GitLab

A repository's admin connects a task tracker in **Work › Where tasks come from**,
under **Other task tools**. Connecting it turns it on: its open issues with your label are
handed out beside the repository's other tasks, and a merged pull request that
names one finishes it there. What to fill in, and what Mergepace reads and
writes: [Linear](tasks/linear.md), [Jira](tasks/jira.md),
[ClickUp](tasks/clickup.md), [GitLab](tasks/gitlab.md). For any other tracker, use the
[webhook](#from-a-webhook).

## Mergepace's list

Teams that don't track work in GitHub issues can keep tasks on Mergepace's
own list, one per repository. It needs the database (`DATABASE_URL`). Turn it on in **Work › Where tasks come from**: **Mergepace's own list**, under
**Changed less often** in the task tools' panel; tasks you add
before that wait there, and the answer says the list is off. Only the
repository's admins can turn a source on or off. With every source off, agents
are told "No task sources are on for this repository; turn one on in Work".

The Overview's **Up next** lists the tasks from every source that is on, in the
order agents get them. Each one shows its source (GitHub, Mergepace's list or
Webhook) and the files it asks for, so you can see what a pushed task wants. A
task's link shows only when it is a web address. With every source off, Up next
says "No task sources are on for this repository; turn one on in Work" and
links to **Work › Where tasks come from**.

### Tasks Mergepace makes itself

**Have an agent add them** under **Knowledge › Files every repository should have** makes one task on this list,
"Add missing repository files: …" (ref `repo-files`; a later one is
`repo-files-2` and so on). It is handed out to agents even when Mergepace's list
is off as a source for your own tasks, and only that task is: the rest of the
list stays unread until you turn the list on. There is never a second open one:
a second press makes none. Its pull request says "Fixes repo-files", so a merge
ends the task. A pull request closed without merging ends it too, and Knowledge
then shows **Make again**; nothing is made until an admin presses it.

### On the Work tab

The **Work** tab is a board of every task, left to right, from idea to
merged: **Up next**, **Working**, **Pull request**, **Review**, **Merging**
and **Merged today**. Each card shows the task's title and one plain note:
why it waits ("After #12 merges", "Waits for you to allow it"), which agent
works on it and for how long, or where its pull request is. The colour on a
card's top edge is its state: green moving, amber waiting, red needs you,
grey not started. A card opens the task's page: the step it is at, **What to
do** and **Done when** (the writer's words, shown as text), its files, its ID, where it comes from and who added it, then what
happened. A task on Mergepace's list has **Edit** and **Remove** there; any
other links to its source. **Needs you** shows only the
red cards; **Mine** only the tasks you last changed and the pull requests you
opened. Up next shows its first five cards, then **N more**; a wide board
scrolls sideways inside its box. The board updates by itself when something
happens in the repository, and within about 2 seconds of a change to
Mergepace's own list (Add, Save, Move up, Remove, or a change through the
connector, the API or the task webhook): the page you come back to after a
press, and your other open tabs of Work and Today, show the list as it is now.

People with write access to the repository add a task with **Add a task**:
a title, **What to do** (what the agent should do and why, in your own words),
the files it may change (tick the repository's folders; a ticked
folder means everything in it, and none ticked means any file; other files,
such as `api/users.go`, are typed under **Type them instead**, one per line,
and are all there is when Mergepace can't read the folders just now), what done
means and a priority (**Normal** unless you pick **Above normal**, **High** or
**Urgent**). Your own ID and a link are under **Your own ID and a link**. A new
task shows in Up next at once. A folder or file the default branch doesn't have
is fine, as the task may add it: the page only says "Not in the repository
yet", in case it is a typing mistake.

Each card's **⋯** menu has what you may do to it, with the same checks as
everywhere else:

- **Edit**, **Move up** and **Remove** (which asks first) on the tasks of
  Mergepace's list. **Move up** puts the task right above the card over it,
  with that card's priority when it is the higher one. When the card over it
  must stay first (Mergepace's own fix, a label your settings put first, or a
  task someone set to be next), there is no **Move up**, and the card says why;
- **Allow** on a task held for a person, and on a pull request that waits for
  its task to be allowed;
- **Hand out again** on a task set aside after too many review rounds, or
  given back twice with no pull request.

An edit form is saved only if the task is still as it was when you opened it.
If someone else saved it meanwhile (or you did, in another tab), nothing is
saved: the form comes back with your text and, beside each field that differs,
what it says now ("Nothing was saved: this task changed since you opened it.
Your text is below, next to what it says now."). Press **Save** again to keep
your text. Changes through the API, the connector's `edit_task` or the command
line send only the fields they change, so two of them at once both stay.

A card shows its priority when it isn't Normal. The limits are the API's
(below); every field that breaks one says why next to it, all at once, what you
typed stays, and nothing is saved. Everyone else who can open the repository sees the
board without the menus. Each change shows in the repository's activity under
your GitHub login. While the list is off, the page says so and links to
**Work › Where tasks come from**; once it is on, **Add a task** shows at once.
Done tasks are kept 90 days, and each merge is on its task's page.

### With the command line, the API or the connector

Add, change and remove tasks with the command line, the API or the
connector. The command line and the API need an **access key made for the
repository** (its Agents page): the server-wide key (`MERGEPACE_API_TOKEN`)
works on every repository at once, so it can't change tasks. Through the
[connector](connector.md), signed in with GitHub, the tools `add_task`,
`edit_task` and `remove_task` do the same for anyone with write access to the
repository: ask your agent to "add a task to Mergepace's list" and it calls
them. The command line is `mergepace task add`, `edit` and `remove` (examples
and flags: [Command line › task](guide/reference/command-line.md#task)).

The same with the API, on `/api/v1/tasks` (`repo` can be left out: it is the
key's repository):

```sh
curl -X POST "$MERGEPACE_URL/api/v1/tasks" -H "Authorization: Bearer $MERGEPACE_TOKEN" \
  -d '{"repo":"acme/app","ref":"LIN-482","title":"Fix the login page","paths":["web/**"],"done_when":"Login works on mobile","priority":1}'
curl -X PATCH "$MERGEPACE_URL/api/v1/tasks" -H "Authorization: Bearer $MERGEPACE_TOKEN" \
  -d '{"repo":"acme/app","ref":"LIN-482","priority":3}'
curl -X DELETE "$MERGEPACE_URL/api/v1/tasks" -H "Authorization: Bearer $MERGEPACE_TOKEN" \
  -d '{"repo":"acme/app","ref":"LIN-482"}'
```

- **The ref** is your own ID, such as `LIN-482` or `docs`: a letter, then up
  to 39 letters, digits, `-` or `_`, and optionally `-` and a number. Leave it
  out and Mergepace makes one, such as `mp-7f3c1a`, and gives it back. Any other
  form is refused, and so are refs starting with `#`: those are GitHub issues.
- **Sending a ref again** (`POST`) replaces the open task with what you send.
  A done task is never opened again: the answer says `ignored`. `PATCH`
  changes only the fields you send and keeps the task's place in the list.
- **The other fields of a task**, all optional: `what` (what and why, in 1 to
  3 sentences), `after` (a list of refs of the tasks it waits for, such as
  `ENG-4` or `#12`), `how_to_check` (the command or steps that show it works),
  `not_in_task` (what a builder could wrongly add) and `design` (the design
  sections it follows, on one line). An agent given the task gets them all;
  "how to check" is only a suggestion, never in place of the repository's own
  checks. A task isn't handed out while a task in its `after` is open. Leave
  them out and the task is as before. Mergepace refuses a field it would
  misread later: a line in `what`, `how_to_check` or `not_in_task` that starts
  like `Paths:`, `After:` or `Done when:`, a blank line in `how_to_check` or
  `not_in_task`, or a ref it can't read. The answer names the field and how to
  fix it.
- **Each answer** gives the task as Mergepace keeps it: `status` (`added`,
  `updated`, `ignored` or `removed`), `ref`, `title`, `url`, `paths`,
  `done_when`, `priority`, the other fields it has and `source` (`builtin`).
  Through the connector, it also names the `repo`.
- **Limits:** a title of up to 200 characters, a done-when of up to 10,000,
  `what`, `how_to_check`, `not_in_task` and `design` of up to 2,000 each, up
  to 10 refs in `after`,
  a URL starting with `http://` or `https://`, valid paths, a body of up to
  16 KB, 1,000 open tasks per repository (a setting) and 60 changes a minute
  per repository. A broken limit answers 400 saying which; too many changes
  answer 429 (wait a minute); a ref another task source owns answers 409; an
  unknown ref answers 404.
- **Every change** shows in the repository's activity with who made it: the
  key's maker (through the connector, your GitHub login), and the `agent`
  name if you send one.
- A pull request that says `Fixes LIN-482` marks the task done when it merges
  (see below).

### From a webhook

A tracker or a planner of your own can add and remove tasks without an access
key, with a signed request to the repository's task webhook:

```
POST /api/v1/tasks/hook/<owner>/<name>
X-Mergepace-Timestamp: <Unix time in seconds>
X-Mergepace-Signature: sha256=<hex HMAC-SHA256 of the timestamp, ".", and the body, keyed with the secret>
```

- **Turn it on** in **Work › Where tasks come from**, as an admin: **Your own
  tool**, under **Changed less often** in the task tools' panel. The row shows the address, with **Copy**, and makes the repository's
  secret and shows it once, on that answer: copy it then. Turned off and on
  again, the webhook keeps the secret it had. **Rotate** makes a new one; it
  asks first, as the old one stops at once. **Test** shows when the last
  request Mergepace acted on arrived and what it did (from the activity), or
  "No request has arrived yet." Tasks it adds go on Mergepace's list, so turn
  the list on too for agents to get them: until then the row says they're
  kept but not handed out.
- **The body** is a task with the same fields and limits as `POST
  /api/v1/tasks` (`ref`, `title`, `url`, `paths`, `done_when`, `priority`,
  `created_at`, `what`, `after`, `how_to_check`, `not_in_task`, `design`;
  `repo` can be left out, the address says it), or
  `{"remove": "LIN-482"}` to remove one. The answers are the same too. Every
  change shows in the repository's activity as made by `webhook`.
- **Sign each request** just before sending it: the timestamp must be within 5
  minutes of Mergepace's clock, and Mergepace acts on one signed request once.
  Sending the same one again answers 409, so to try again, sign again with the
  current time. A request answered 429 (too many changes in the last minute)
  or 503 changed nothing and can be sent again as it is, within its 5
  minutes, unless the answer says to sign it again.
- A bad or missing signature answers 401. While the webhook is off, or the
  repository has no secret, the address answers 404, the same as one that
  doesn't exist. Each such request counts against the sender's address: after
  a few of them it answers 429 with `Retry-After`, so wait as that header says,
  then turn the webhook on, or stop the sender, before trying again. After an organization's data is deleted, its repositories'
  webhooks answer 404 the same way, as if there were no secret. Without `MERGEPACE_TOKEN_KEY` (which keeps the secret
  sealed) or the database, it answers 503 saying what to set.
- **After a rename or a move** to another owner, the repository's webhook is
  at its new address, `/api/v1/tasks/hook/<new owner>/<new name>`, and its
  secret stops working: it was sealed for the old name. The new address
  answers 503 saying so, and the old one answers 404. In **Work › Where tasks come from**, press **Make a new secret** and sign with the new
  one. A rename that only changes upper and lower case keeps the secret.

#### Shell

```sh
body='{"ref":"LIN-482","title":"Fix the login page","paths":["web/**"]}'
ts=$(date -u +%s)
sig="sha256=$(printf '%s.%s' "$ts" "$body" | openssl dgst -sha256 -hmac "$TASK_HOOK_SECRET" -hex | sed 's/^.* //')"
curl -X POST "$MERGEPACE_URL/api/v1/tasks/hook/acme/app" \
  -H "X-Mergepace-Timestamp: $ts" -H "X-Mergepace-Signature: $sig" -d "$body"
```

On a shared machine, `-hmac "$TASK_HOOK_SECRET"` puts the secret on the
command line, where others can see it (`ps`); use the Go form there.

#### Go

```go
import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strconv"
	"time"
)

func sendTask(url, secret string, body []byte) (*http.Response, error) {
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(ts + "."))
	m.Write(body)
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Mergepace-Timestamp", ts)
	req.Header.Set("X-Mergepace-Signature", "sha256="+hex.EncodeToString(m.Sum(nil)))
	return http.DefaultClient.Do(req)
}
```

Sign the exact bytes you send: don't re-encode the JSON after signing.

## How a merge ends a task

When a pull request merges into the default branch, Mergepace reads the tasks
its description says it finishes: `Closes`, `Fixes`, `Resolves` or `Done`
(any form, such as `fixed` or `closes`, in any case, with or without a colon),
then the task's name, such as `Fixes #12`, `Done LIN-482` or `closes: mp-7f3c1a`.

- The name must be the whole word: `Fixes LIN-482x` isn't LIN-482, and
  `acme/app#4` or `prefix#12` name nothing. Punctuation after it is fine:
  `Fixes #12: the bug` and `Fixes LIN-482: login` count.
- Only tasks that exist count: a task in one of the repository's task sources
  that are on, or one an agent holds a claim on. "Fixes the login bug" ends
  nothing when no task "the" exists. A task only a claim is on counts too, so a
  merged pull request that names it gives that claim back, whoever holds it.
- For each such task, Mergepace gives back the claims on it and marks it done
  where it came from: a task on Mergepace's list is marked done. For a GitHub
  issue (`#12`), GitHub closes the issue, and Mergepace gives back its claims
  when the issue closes, as before.
- At most 50 tasks per pull request; the rest aren't read.
- A pull request from a fork, one merged into another branch, or one closed
  without merging ends nothing.

Tasks Mergepace makes itself (the fix for a red main, and the docs and
release-notes tasks) don't end through this list: they end when their pull
request merges, as the table at the top of this page says.

The same words tell Mergepace which task an open pull request is for, so
`Done LIN-482` makes it that task's pull request. An agent's pull request
from a branch with its task's name (`LIN-482`) is that task's too: the task's
page shows it and when it merged, and the Report counts the task as done by
it. The branch doesn't mark the task done, only the words do, so agents are
told to write them for a task from any list.

### When a task is canceled in its tracker

Cancel or delete a task in Linear, Jira or ClickUp, or close it in GitLab, and the work on it stops, as it does for a GitHub issue you close:

- The agent that holds it is told to stop at its next call (`renew_claim`, `next_task`, `claim_task` or `can_merge`), and its claim ends.
- A pull request that says it finishes the task isn't merged by Mergepace, and `can_merge` answers no, with the reason: "LIN-482 was canceled in Linear. So this pull request isn't merged." Close it. If the work is still wanted, open the task again in its tracker, or merge the pull request yourself.
- Before a task of a tracker is handed out, Mergepace looks at it there once more, so one you canceled a moment ago doesn't go out.

A task you mark as done doesn't hold its pull request. While the tracker doesn't answer, or its key can't see the team, project or list any more, Mergepace can't tell: the agent keeps its task, the pull request isn't merged, and Mergepace looks again by itself. Merge it yourself if you don't want to wait.

### When another pull request already did the task

An open pull request that says `Fixes #155` stops holding its files when every
issue it closes was already closed by another pull request merged into the
default branch in the last 24 hours. Other tasks on those files can then go
ahead. This happens on its own, with nothing to ask or answer. If one of the
issues was closed some other way, was closed by a pull request that didn't
merge, or Mergepace can't read the merged pull request, the pull request keeps
holding its files. A pull request that also says it fixes a Mergepace task
(`Fixes mergepace:fix-main`) keeps holding them too. Close such a pull request,
or push to it again if it adds something.

Such a pull request shows under Stuck now (and in the `stuck` list the
repository's status gives agents) as `task_done_elsewhere`: "#2688's task #155
was done by #2682. Close it, or push again if it adds something."

### While changes are requested on a pull request

An open pull request holds the files it changes. While it also has a "Request
changes" review on its current head, it holds the files of the task it closes
too (the `Paths:` line of its `Closes #N` issue), so new work can't take a file
the fix needs, such as a docs page the review asks you to change. Other tasks
on those files wait ("held by PR #N"). The agent that fixes the pull request
isn't held by it and may claim them.

The extra hold ends as soon as the pull request gets a new commit, or an
approval on its current commit. It then holds only the files it changes.
Mergepace works this out from reviews it already knows about and the task
list it already read: nothing more is asked of the git host, and no review
text is read. If the task's `Paths:` line can't be found, nothing extra is
held.

### Files only one pull request at a time changes

Some files are changed by many tasks at once, such as an API description or a
routes file. List them in **Work › Order**, under **Changed less often**, in **One change at a time** (the `routing.one_at_a_time` setting, up to 50
files or patterns). While an agent's open pull request changes one of them,
`next_task` doesn't hand out a task whose `Paths:` line names it, even when
the two don't change the same file: a pattern such as `api/*.yaml` counts as
one file. The task waits, and What happened records it as held, with the
file. A task without a `Paths:` line isn't held by this list, and people's
pull requests don't hold anything through it.

The list is empty by default. Adding a file saves at once; removing one is
looser, so Mergepace shows the "Looser:" line first and saves only when you confirm. Only the repository's admins can change it. An
organization or project can set it for all its repositories with the
settings API (`routing.one_at_a_time`, see
[the API reference](guide/reference/agent-tools-and-api.md)), and lock it,
or let repositories only add files ("only stricter").

### Folders with nothing open first

Pull requests in the same folder queue behind each other for merging, so
Mergepace hands out a task in a folder with no open agent pull request before
one in a folder that already has some. This is on by default. To turn it off,
answer **No** to **Quiet folders first** in **Work › Order**, under **Changed less often** (the `routing.folders_first` setting). Off, tasks keep their
plain order. Turning it off is looser, so Mergepace shows the "Looser:" line
first and saves only when you confirm. Only the repository's admins
can change it. An organization or project can set it with the settings API
(`routing.folders_first`), and lock it, or let repositories only turn it on
("only stricter").

### Tasks handed out first

To get one task done before the rest, list it in **Work › Order**, under **Changed less often**, in **Tasks moved to the top** (the `routing.first` setting): type its number (`12`) or its tracker ID (`LIN-482`) and choose **Hand it out first**.
Up to 10 tasks can be listed. `next_task` hands out tasks in this order: fix
main, Mergepace's fix tasks, urgent tasks, tasks with a focus label, the tasks
listed here (in the order they were added), then the rest. A listed task
stops being handed out first after 7 days, or when it is done, whichever
comes first; choose **Hand out first** again to give it 7 more days.

Listing a task never gets it past a hold: a task that waits for another pull
request, an `After:` line, a question or a file clash still waits, and the
next free task goes out instead. Only the repository's admins can change the
list. It is saved for the repository only, so it isn't in `.mergepace.yml`
and an organization or project can't set or lock it.

### How `After:` and `Paths:` lines are read

People write them in many ways, and Mergepace reads what the page shows.
`After:` takes `#8`, `owner/name#8`, a pasted link to an issue, `[#8](link)`,
a word before the number (issue, task, ticket), a list under it and a
task-list line (`- [ ] After: #8`). An `After:` line with words but no number
that can be read holds the task for a person: **Needs you** shows the line to correct, so it is never handed out before the task it needs.
`After:` with nothing after it means nothing. `Path:` is read as `Paths:`, and
`[docs/a.md](link)` is read as `docs/a.md`. With two `Paths:` lines the last
one counts, and the task's card says "Two Paths lines: only the last one
counts."

### A task only a person does: `For: a person`

Put `For: a person` on a line of its own in a task's text and no agent is
handed it: Mergepace doesn't start a builder for it, and it doesn't count as
free work. Work and **Needs you** say "Waits for a person to do it", and
`repo_status` names it. A person's own session can still take it, and its pull
request merges by the same rules as any other. The line only holds work back:
it allows nothing, so a task that needs an **Allow** still needs it. It is read
in any case, in every task source, and not inside a code block; any other
words after `For:` change nothing. Take the line out and the task goes out as
usual.

The task's pull request is the person's too. When a review asks for changes,
its tests fail, it has a merge conflict or its checks are missing, no builder
is started to fix it, and **Needs you** has one row, such as "Changes asked on
#12. It is yours to fix." The row goes when a new commit is pushed or the pull
request merges or closes. Reviewers are still started for it, it merges by the
same rules, and Mergepace still brings it up to date with main when
`branch_updates` is on. A pull request that fixes a red main is still fixed by
agents. While the tasks can't be read, no builder is started for any fix until
they can.

### A pull request never waits for its own task

A pull request waits for the tasks on its `After:` lines, but never for the
task it is the work of: one its description closes ("Fixes #10") or is part
of, or one its branch names ("fix/10-a-title"). That task closes only when the
pull request merges, so waiting for it would start no builder or reviewer. Its
other `After:` tasks still count.

### When a task needs a file an open pull request holds

An agent that needs files beyond its task's paths asks for them with
`add_files`. When one of them is a file another open pull request changes,
Mergepace adds none of them, and the task now waits for that pull request by
itself: the answer says "This task now waits for #N. Release the claim." No
one needs to add an `After:` line to the issue. Until #N merges or closes, no
agent is given the task or can claim it, and no agent is started for it (it
shows "PR #N" where Today lists what comes next). When #N merges or closes,
the task goes out again as usual.

The file it waited for is then kept for it. The next agent given the task
(by `next_task` or `claim_task`) gets that file in its claim along with the
task's paths, with no `add_files` needed. Until then, any other task whose
paths include the file waits too: it is skipped with "waits for #T, which
waited for this file first" (where #T is the first task), and counts with
the tasks that wait for files. A task that never waited isn't affected,
and neither is a fix to a pull request that is already open. The file
stays kept while the first task is held for another reason (another file in
use); it is let go once the task is handed out. A task that isn't ready (an
`After:` line, a question, a split) lets it go after 24 hours, and as soon as
its Paths line no longer lists it. It is never held against the tasks on the
task's own `After:` line. Keeping the file never gets the first task
past a hold: its other files must still be free.

Only Mergepace's own refusal counts: nothing is read from issue or comment
text. A file another agent's claim holds (with no pull request yet) works as
before: the task doesn't wait on its own.

### How Mergepace reads a task's text

Before a task is handed out, Mergepace checks its text and, on Today, says
"Needs a look" for what would stop an agent. It accepts the usual ways of
writing it:

- **Done when** can be a heading (`## Done when`) or a label (`Done when:`
  or `**Done when:**`) with a list under it, with `- [ ]` boxes or plain
  bullets or numbers, or a label with the sentence on the same line
  (`**Done when:** the page loads`). Prose that only starts with the words
  ("Done when the tests pass") is not a label.
- **A new file** in `Paths:` needs `(new)` after it. For a test file or a
  doc (`.md`) in a folder that already exists, Mergepace accepts it without
  the mark and only notes that it is new. A new source file, or any file in
  a folder that doesn't exist yet, still needs `(new)`.

### When a task has no Paths line

A task with no `Paths:` line shows **Suggested files** on Today, under **Up
next**: the files and folders its title and text name that are in the
repository (a file comes with its test file, a folder as `folder/**`, at
most 10). They show on the task's row, next to the button. Mergepace works
them out from the repository's list of files, which it reads from GitHub in
the background at most once per commit on the default branch. When it finds
nothing, the row shows nothing.

Press **Use these** to keep them as the task's files. From then on agents
get the task with those files, on every Mergepace server and after a
restart. Nothing is written to the issue or the repository. The suggestion
alone never sets anything: only the press does, and only by someone with
write access to the repository (with sign-in with GitHub off, whoever can
open the pages, as for the repository's other page changes). A task held
under **Needs you** for having no `Paths:` line is released by its kept
files, as **Allow** releases it, so there the button shows, and works, only
for whoever may press **Allow**: someone signed in with GitHub with write
access. If the files
the page showed have changed by the time you press, nothing is kept and the
page asks you to look again.

A `Paths:` line added to the task later wins: Mergepace uses it and forgets
the kept files.

### When a task is set aside: Split it?

A task set aside after too many review rounds (see
[usage](usage.md#tasks-set-aside-after-too-many-review-rounds)) gets a proposed split from the next planner run: two to
five smaller tasks with narrower files, written from what the reviews found.
It shows on Today under **Needs you** as one item, in place of the task's own
row: "#40 was set aside after 3 review rounds. Split it into 3 smaller
tasks?", with the new tasks' titles listed. The titles and the planner's
reasons are shown as plain words, never followed as instructions.

A review round is one commit of the task's pull request: several reviews
asking for changes on the same commit count as one round, and the next
round starts when the builder pushes a new commit and a review asks for
changes on it.

- **Apply split** (admins) opens the new tasks as issues with your task
  label, closes the task's pull request, then closes the task with a comment
  that links the new ones. Only the pull request Mergepace saved with the
  task is ever closed. If GitHub fails half way, press it again: tasks
  already opened are used again, not opened twice.
- **Hand it out again** (people with write access, signed in) starts the
  task's review rounds over, as it always does, and drops the split.
- **Close** (admins) hides the item, and no split of that task is proposed
  again for 30 days. The task's own "Needs a person or a split" row comes
  back.

If nobody answers within 24 hours of when the split was proposed, Mergepace
agrees to it: the item then says "Agreed on its own after 24 hours. The
planner files it next; Apply split does it now." The next planner run opens
the tasks and closes the pull request. Mergepace itself writes nothing to your repository unless a
person presses **Apply split**. The 24 hours are fixed, and the time is saved,
so a restart doesn't start them over. Mergepace checks them when someone
opens Today and when a planner run starts. You can still press any of the
three buttons on an agreed split. Each press, and each split agreed on its
own, is a line in What happened.

### When builders give a task back with no pull request

A builder that takes a task and gives its claim back without opening a pull
request (it found nothing left to do, or got stuck) leaves the task free
again after about two minutes. When that happens **twice in a row**,
Mergepace sets the task aside instead, so builders stop picking it up over
and over:

- `next_task` hands out the next task, and its skip for this one says
  "given back twice with no pull request". `claim_task` refuses it too, even
  to the builder that gave it back. Its files are free for other tasks.
- Today shows it once under **Needs you**: "#40 “…” Builders gave it back
  twice with no pull request.", with what is still unchecked in its **Done
  when** list. Read its last comments: if it is already done, press **Close
  on GitHub ↗** and close the issue; if not, correct the issue if it needs
  it and press **Hand it out again** (people with write access, signed in
  with GitHub).
- `repo_status`'s `held` names it the same way, and the dispatcher's line
  says "1 task waits for a person: builders gave it back twice (#40)".
- A planner run sees it in its `start_info` `set_aside` list (`given_back`,
  with no pull request to close), so it can close the issue or rewrite it.

The count is saved, so a restart or another server copy keeps it. It starts
over by itself only when a pull request for the task opens, when the task's
`Paths:` line changes, or when you press **Hand it out again**. Editing the
task's other text, an `After:` line or a comment doesn't start it over. A
give-back made while the task has an open pull request isn't saved, and one
made just before a pull request for the task merged or closed isn't counted.
A pull request that says "Part of #40" (one slice of a bigger task) counts the
same way as one that says "Fixes #40", though it never takes the task: once it
has merged, the next builder gets what is left. A claim given back while the
task carries the question label isn't counted either: the builder asked, it
didn't give up.
Mergepace counts claims and pull requests only: it never reads what the
comments say.

### When a task is edited after it was labelled

A task's text (its `Paths:` and `After:` lines included) counts as approved
when someone with write access adds the task label, opens the issue with
it, or edits the text. A task from Mergepace's own list or a webhook counts
as approved as it is.

If someone **without write access** edits the text after that, Mergepace
stops handing the task out until a person with write access looks at it:

- `next_task` skips it and `claim_task` refuses it, with the reason
  `edited_after_label`: "Edited by <login> after it was labelled; a
  maintainer re-adds the label, or presses Accept on the task's page, to
  use it". Today's **Up next** shows the same words.
- To use it again, someone with write access presses **Accept** on the
  task's page (`/r/<owner>/<name>/task/%23<number>`), removes the task label
  and adds it back, or edits the text themselves. Each makes the text as it
  reads then the approved one.

The task's page shows who edited it and its text as it is now, marked as
outside text: read it before you accept it. **Accept** shows only to people
with write access, signed in with GitHub (Mergepace asks GitHub again when
you press it); everyone else sees who can accept it instead. If the text
changes between opening the page and pressing **Accept**, nothing is
accepted: the page shows the new text to read first. The accept, with who
pressed it and when, shows on the task's page and in **Report › Changes merged › Everything that happened**. Without sign-in on the server there is no **Accept**: re-add the
label instead.

Mergepace fails closed: an edit whose author's access GitHub can't confirm
holds the task too, and so does a text that changed while no webhook came
(then it says "Edited by someone"). Edits by people with write access are
taken as they are.

Tasks labelled before Mergepace kept this count as approved as they read
the first time Mergepace sees them, so they aren't held. What is approved,
and who edited it, is saved in Mergepace's database (the text itself is
never kept, only a fingerprint of it), so a restart or another server copy
holds the same tasks.

## Picking label names

In **Work › GitHub issues** (the other labels are under **Changed less often**, in **Labels that say more**), the task, urgent, strong, light and question labels (and the plan label
with the planner) are choices from your repository's labels, with the saved one
selected. A saved label the repository doesn't have yet shows with "(not on the
repository yet)" next to it, so nothing you saved disappears. For a label that
doesn't exist yet, open **Type another name** under the choice and type it;
Setup's **Create the label** makes the task label and says "Created the label …" when it is done. A name typed there is saved
instead of the choice. If Mergepace can't read the repository's labels just now,
each field is a typed box. Saving works as before: renaming or clearing the task
or question label shows "Looser:" first. The page reads the labels at most once
every 10 minutes, so a label you just made may take a while to show.

## Docs tasks

Off by default. To turn them on, add this to `.mergepace.yml`:

```yaml
docs_tasks: on
docs:
  watch: [internal/**, cmd/**]   # changes here need docs
  # paths: [docs/**, README*]    # your docs (this is the default)
```

- Nothing happens until `docs.watch` is set. It lists the folders whose changes
  should come with docs.
- After a pull request merges that changed a watched file and no docs file,
  Mergepace makes the task "Docs for #N". It names the files that changed, and
  its files are your docs paths.
- At most one docs task per merged pull request, and at most 10 for one day's
  merges.
- A docs task that no builder takes within a day ends by itself.
- Pull requests that fix a task Mergepace made, a docs task included, never get
  a docs task of their own.

**When the docs need no change**, the builder gives the claim back with a
reason and one line saying why. Mergepace then closes the task, and it stays
closed after a restart:

```json
{"lease_id": "…", "reason": "no_docs_needed", "why": "Only tests changed."}
```

That is `release_claim` in the connector. The HTTP API takes the same two
fields on `POST /api/v1/release`, and the CLI takes them as
`mergepace release --lease ID --no-docs-needed "Only tests changed."`.

`no_docs_needed` works only for a docs task. Any other task refuses it and
keeps the claim.

## Release-notes tasks

Off by default. To turn them on, add this to `.mergepace.yml`:

```yaml
release_notes: weekly            # or every_20_merges (any number from 5 to 200)
# release_notes_path: CHANGELOG.md   # the file the notes go in (this is the default)
```

- "Since" is the date of the newest commit that changed the release notes
  file. If no commit ever changed it, the first notes cover the last 7 days.
  They never reach back more than 30 days.
- **weekly**: due once a week has passed since that date and something
  merged since then.
- **every_N_merges**: due once N pull requests merged since that date.
- The task, "Release notes since <date>", lists the merged pull requests'
  numbers. Its only file is the release notes file.
- The builder only writes the notes. Tagging and publishing a release stay a
  person's step, or your repository's own CI's.

A value Mergepace can't read in `docs_tasks` or `release_notes` turns that
task off. In the file, Mergepace refuses it and says what to write instead.

## Setting them for one repository

On the repository's **Agents** page, open **Docs writer**:

- **Docs tasks**: after a merge, **Update the docs**, with the folders that are
  watched and where the docs are (typed, one a line).
- **Release notes**, under **Changed less often**: never, every week, or every
  10 or 20 merges (or another number), and the file.

Only the repository's admins can change them. They are put over the server's
`.mergepace.yml` values; what you leave as it is keeps following the server.
Turning docs tasks or release notes on, watching more folders, or making release
notes come sooner shows a "Looser:" line first, because it makes more work for
agents (and so more starts); nothing is saved until you confirm. Turning
them off needs no confirmation. A value Mergepace can't read counts as off.

If no folder is picked while the server sets some, the server's folders stay;
turn docs tasks off to stop them.

## The planner agent

Off by default. The planner is an agent Mergepace can start to help your
builders, with the setting `planner`:

- **Off**: no planner. Builders' questions wait for a person.
- **Answer questions** (`questions`): it answers builders' questions from your
  agent rules and designs, or says a person must decide. It writes no tasks
  and adds no task label.
- **Questions and plans** (`questions_and_plans`): it also turns issues with
  the plan label into tasks for builders, and writes tasks and makes your
  issues ready when free tasks run low.
- **Everything** (`all`): it also files the follow-ups from reviews as issues
  after a merge.

When it writes a task's `Paths:` line, it keeps off busy files: a file that 3
or more open tasks or pull requests already name goes in only when the task
must change it (a new file in the same package is better), and a task that
needs 3 or more of them is split or chained with `After:`. When it makes tasks
ready, it puts first the ones that 3 or more others wait on (by `After:` or
shared files), using what Mergepace already knows.

`planner_daily` (default 20, from 1 to 50) caps the planner runs that wrote no
task in a day; every run still counts inside the agent starts a day.

Set the planner in **Agents › Planner**, and **Planner runs a day** under
**Changed less often** there, or set both in `.mergepace.yml`.
Only the repository's admins can change them. Raising the planner shows the
"Looser:" lines first ("Agents may answer builders' questions, write task
issues, make existing issues ready and set tier labels", and from Questions
and plans on, "Agents may create task issues that builders take");
nothing is saved until you confirm. Lowering it needs no confirmation.
A value Mergepace can't read counts as Off, and a number of starts outside 1
to 50 counts as 6.

Two more settings sit under the choice and show as soon as you pick a choice
that uses them:

- **Issue label for plans** (`tasks.plan_label`, default `plan`), with
  Questions and plans or Everything: add it to an issue and the planner turns
  the issue into tasks. It must differ from the task, urgent, strong, light
  and question labels. Left empty, the server's plan label is used. Renaming
  it while the planner makes plans shows "Looser:" first. A repository whose
  task or question label was already `plan` before this setting came keeps
  saving its other changes; rename one of the two labels to tell them apart.
- **File follow-ups as tasks** (`planner_follow_up_tasks`, off by default),
  with Everything: the planner's follow-up issues get the task label, so
  builders take them without a person. Turning it on shows "Looser: follow-up
  issues from reviews go to builders without a person" first. Off, a person
  adds the task label.

### Who writes the planner's tasks

**Agents › Planner** has one more, under **Changed less often**: **Who writes
its tasks**.

- **The planner** (the default): the planner opens its own task issues, as
  before.
- **Mergepace, in GitHub issues**: the planner sends each task to Mergepace,
  which writes it there in one format. It's offered only while GitHub issues
  is on above, because that is the only place Mergepace can write tasks in for
  now. With more places, you pick one; Mergepace never picks for you, and if
  the place you picked is turned off, the planner writes its own tasks until
  it is on again.

Only the repository's admins can change it. Picking Mergepace asks first:
"Looser: Mergepace may create tasks in GitHub issues, and agents may build
them without a person adding the label." On a public repository, or one whose
visibility Mergepace can't read, it adds "Text from strangers can influence
what the planner writes." Nothing is saved until you confirm. Going
back to the planner needs no confirmation.

An organization or a project can set it for its repositories and lock it
(`tasks.planner_tasks`, `planner` or `github`). A value Mergepace can't read
counts as the planner.

With Mergepace picked, the planner's instructions tell it to send each new
task with `add_task` and its start ID, as fields (title, what, Done when,
Paths with "(new)" after a file the task creates, After, how to check, not in
this task, design, the lines your agent rules ask for, and its tier).
Mergepace then:

- checks the task first: no "Done when", a path that wouldn't read back the
  same, an `After` ref that names no task, or a line Mergepace would misread
  writes nothing, and the answer lists each problem with its fix;
- writes the text in the [one task format](design/tasks/README.md#one-task-format-amendment-2026-12-23-reviewed-the-same-day),
  opens the issue with the task label and the tier's label (`strong` gets the
  strong label, `light` the light one, `standard` none), and answers its ref;
- saves the run, the title and the text's hash before it opens anything, so
  the same task sent again, also after a crash, opens nothing twice. The same
  title with other text is refused and names the task that exists;
- writes at most 5 tasks for one run, counted by Mergepace.

The start ID works only for that run: with its own start key, or through the
connector from the account that took the start with `start_info`, while the
run is open. When Mergepace can't write (no task label set, the app may not
write issues, issues turned off, the 5 used), the planner gets the reason and
nothing goes to another place. A task Mergepace wrote this way is handed out
without a person adding the label while its text is unchanged; one without
Paths, or whose Paths could reach the agent rules, `.mergepace.yml` or CI,
waits for a person, whatever the Improvement ideas setting says. So does an
agent's pull request for such a task that changes any of those files, at
merge, until a person presses **Allow** on it under **Needs you**; when
Mergepace can't read your tasks to tell, it needs a person too. With **The planner** picked, `add_task` with a start ID
writes nothing and says so, and the planner opens its own tasks.

One more sits under the choices whatever you pick:

- **Who accepts ideas** (`ideas`): who accepts `idea` issues. **Ask a person**
  (`ask`, the default): they wait for a person, as before. **Agents decide**
  (`decide`): with Everything, the planner may accept ideas from your team
  that make it faster, cheaper or more reliable, and turn them into tasks.
  Choosing it shows "Looser: agents decide which improvements get built"
  first; back to Ask a person needs no confirmation. Mergepace then starts
  the planner for new ideas (see "When it starts the planner" below) and
  holds risky tasks (below).

  **Tasks held for a person.** With Agents decide, agents may write tasks
  themselves, so Mergepace keeps a floor of its own: it doesn't hand out (or
  let an agent claim) a task whose `Paths:` line is missing or can't be read,
  or names a file, folder or pattern that could reach:

  - agent rules: `AGENTS.md`, `CLAUDE.md`, `CLAUDE.local.md` and the other
    agents' rules files and folders (such as `GEMINI.md`, `.claude/`,
    `.cursor/`, `.grok/`), in any folder;
  - `.mcp.json`, the MCP servers (so the tools) an agent gets, in any folder;
  - `.mergepace.yml`;
  - CI files: `.github/`, `.gitlab-ci.yml`, `.circleci/`, `Jenkinsfile` and
    the like.

  "Could reach" is read on the files your default branch has. A pattern or a
  folder (`**`, `*.yml`, `docs/**`, `docs`, `packages/web*`) is held only when
  it reaches one of these files that is there now: `internal/sim/**` goes out
  as usual when nothing under `internal/sim/` is one, and `docs/**` is held
  once `docs/AGENTS.md` exists. Names are matched in any case, so
  `docs/agents/claude.md` counts as `CLAUDE.md`. An entry that names one of
  these files or folders itself (`AGENTS.md`, `.github`,
  `.github/workflows/ci.yml`) is held even before it exists. When Mergepace
  can't read your files (the git host doesn't answer, or the repository is too
  big to list whole), it reads on the safe side instead: any pattern or folder
  that could reach one is held. A path with a `\`, a `{a,b}` choice or a
  `[!a]` class is always held, since tools read those differently. So is a
  `Paths:` line with an entry Mergepace reads only in part, such as
  `src/a.go and docs/AGENTS.md` or a path with `..`: it is held as one that
  can't be read. A pull request that adds one of these files later still needs
  a person at merge (below). A held task stays held until someone with write
  access presses **Allow** (**Allow all** when several wait) on the one
  item under **Needs you** on the repository's **Today** page (they need to sign in
  with GitHub first). The item lists every held task and names the file behind
  each hold ("It reaches `docs/AGENTS.md`"); **Allow all** saves one allow for
  each, as **Allow** does. A held task whose pull request an agent already
  opened stays on that item too, so the files it is held for can still be
  allowed. `repo_status` names the same file in each of its
  `held` lines. Agents asking for a held task are told so. An allow counts for the
  `Paths:` line it was given for: change the line and the task is held again
  until it is allowed again. A `Paths:` line Mergepace can't read stays held
  even when allowed, since its files can't be told: correct the line.

  Claims are held the same way. An agent that claims work itself
  (`claim_task`) names the files it will change, and when any of them could
  reach these files, the claim is refused unless each such file sits inside
  the `Paths:` line of the task it claims and a person allowed that task with
  **Allow** on Today. A claim under a name that isn't one of your ready tasks
  has no `Paths:` line, so it is refused. A file that doesn't exist yet counts
  too: a claim naming a new `internal/sim/AGENTS.md` under a task whose
  `Paths:` line is `internal/sim/**` is refused, even though that task goes
  out as usual. To let an agent change such a file, name it in the task's
  `Paths:` line (the task is then held) and press **Allow** on Today. The
  agent is told which file was refused and why. Allows
  are kept in the database, so they last through restarts; without a database nothing can be allowed and such tasks
  stay held. With Ask a person nothing is held this way, but for tasks
  Mergepace wrote for the planner (above). At merge, an agent's
  pull request for a task nobody allowed that changes any of these files
  needs a person too, with **Allow** under **Needs you**. So does an agent's
  pull request that changes any of them and names no task Mergepace can find:
  there is nothing to allow, so a person with write access approves it on
  GitHub (it shows under **Needs you**) or closes it. When Mergepace can't
  read the planner's record of the task, the row says so, and **Allow** works
  the same way. See "Agent rules,
  `.mergepace.yml` or CI from a task nobody allowed" in
  [merge rules](merge-rules.md).

Only admins change them. A plan label Mergepace can't read counts as `plan`,
a follow-up value it can't read counts as off, and an ideas value it can't
read counts as Ask a person.

When it starts the planner (at most one at a time, never while main is
broken):

- **A question**: an issue or pull request has the question label and a
  "Question:" comment from someone with write access that the planner hasn't
  answered yet. Each issue gets at most two answers.
- **A plan** (Questions and plans or Everything): someone with write access
  adds the plan label to an issue. The planner turns it into at most 5 task
  issues with the task label, lists them on the issue and removes the plan
  label. A plan label added by someone without write access starts nothing.
  Each time the label is added gets one planner, and an issue gets at most one
  a day: added again sooner, the label waits for the day to pass.
- **An idea** (Everything, with Improvement ideas set to Agents decide):
  someone with write access opens an issue with the `idea` label, or adds the
  label to one (an agent Mergepace started counts as its account does). The
  planner reads it and comments "Accepted:" (and writes the tasks), "Not
  taken:" or "Needs a person:". The label is `idea` (any case). An idea
  opened or labelled by someone without write access, or by an account whose
  access Mergepace can't tell, starts nothing: it waits for a person. Each
  idea gets one planner, and a restart doesn't start it again (adding the
  label again a day or more later counts as a new idea). When
  Mergepace can't read which ideas wait, it starts no planner for them (nor
  for follow-ups) and tries again at its next run.
- **Follow-ups** (Everything): a pull request merges while follow-ups it or
  its reviews listed under "Follow-ups (not blocking)" are still waiting.
  Each such pull request gets one planner, once. The planner gets the waiting
  follow-ups when it calls `start_info` (as outside text, each with an ID),
  files one "Follow-ups from #N: what is left" issue per pull request, skips items an open
  issue already covers, and marks each one filed or skipped with
  `mark_follow_ups`. When Mergepace can't read which follow-ups wait, it
  starts no planner for them and tries again at its next run.
- **A low runway** (Questions and plans or Everything; Answer questions starts none): fewer tasks are free than the
  agents Mergepace wants working now, and no other planner work waits. At
  most one such start an hour. The planner keeps the runway full from your
  existing issues first: it adds the task label to an issue opened by someone
  with write access that has one `Paths:` line and a "Done when" list, whose
  `After:` issues and pull requests are all closed or merged, and that has
  neither the question nor the plan label. It corrects a task's `Paths:` or
  `After:` line when it breaks your agent rules (keeping one `Paths:` line,
  with a comment saying what changed), then writes new tasks for the rest:
  at most 5 made ready or new in a run. So you need no planner prompt of
  your own on a schedule.

Questions go first, then plans, then ideas, then follow-ups (the oldest
merge first), then a low runway. When
planner starts a day are used up, the rest waits for the next day.

Tier labels: on the tasks it writes, makes ready or corrects, the planner adds
or removes the strong and light labels (`tasks.strong_label` and
`tasks.light_label`, `agent-strong` and `agent-light` unless you changed them in
`.mergepace.yml` or in **Work › GitHub issues**; the planner is told the saved names) only as
your agent rules (`AGENTS.md` or `CLAUDE.md`) say which tasks get which tier;
when they say nothing, it adds none and removes none. It never adds the plan
or question label, and removes the question label only from a question it
answered.

The repository's **Today** page shows how many follow-ups are waiting ("Small
follow-ups"). Below Everything it also says to set the planner to Everything in **Agents › Planner** to have them filed.

## The improver agent

Off by default. The improver is an agent Mergepace can start to look at how
your agents work together (merges, reviews, stuck work) and open bug and idea
issues about it. It never changes code. The setting `improver`:

- **Off**: no improver.
- **Once a day** (`daily`): it looks at most once a day.
- **Every 6 hours** (`every_6h`): it looks at most every 6 hours.

Either way it starts only when a pull request merged or something got stuck
since its last look. `improver_daily` (default 4, from 1 to 50) caps improver
starts for the repository in a day, inside the agent starts a day.

Set the improver in **Agents › Improver**, and **Improver runs a day** under
**Changed less often** there, or in
`.mergepace.yml`. Only the repository's admins can change them.
Turning it on shows "Looser: An agent may open bug and idea issues about how
the team works" first; nothing is saved until you confirm. Changing how
often, or turning it off, needs no confirmation. A value Mergepace can't read
counts as Off, and a number of starts outside 1 to 50 counts as 4.

When it's on and a launcher serves the improver role, Mergepace starts an
improver once its time has passed since the last one (6 hours, or a day), and
only if a pull request merged or something showed up in Stuck now since then:
one at a time, at most the improver starts a day, and none while main is
broken.

## Setup suggests what to watch

While `docs.watch` isn't set, Setup can suggest it: an optional row, "Keep the
docs up to date", names up to three top folders whose changes most often came
with docs changes in merges of the last 90 days (at least 3 merges behind each,
at least half with docs). Mergepace reads at most 100 merges, once a day for
each repository. If it can't read them, or nothing stands out, there is no row.

### When a merged pull request's issue stays open

Sometimes GitHub doesn't close an issue even though a pull request that says
`Fixes #12` merged into the default branch. Mergepace doesn't hand that issue
out again: for the 24 hours after the merge, `next_task` skips it and
`claim_task` says to wait, both with the reason "#12 was already done by #30,
which merged; close the issue". Mergepace doesn't close the issue itself, so
close it on GitHub. It uses only the merged pull requests it already keeps, so
it makes no extra calls to GitHub.

The issue also shows once under Today › Needs you (and in the `stuck` list
that `repo_status` gives agents, as `issue_done_elsewhere`): "Close #12: #30
already fixed it." It goes away when you close the issue, or when you reopen it
after the merge.

Only pull requests merged into the default branch count, and only an issue
the pull request names the way GitHub reads it. If you reopen the issue (or put
the task label back) after the merge, it is handed out again. If Mergepace
can't read the merged pull requests, nothing changes: the issue is handed out
as before.

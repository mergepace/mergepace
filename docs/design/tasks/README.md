# Tasks from anywhere (approved 2026-10-31)

> **Amended 2026-12-23** ("One task format", at the end): a task is a set of fields that Mergepace checks and writes in each platform's own form.
>
> **Amended 2026-11-07** (docs/design/hosts, "Trackers at the project level"): a task source can be set on a project; `Tasks` and `Done` take a scope; `Task` gains `Repo` with the rule for which repository gets a task.

## Problem

Mergepace hands out tasks only from GitHub issues carrying a label (`agent-ready`). The router reads `github.Issue` directly (`internal/route/route.go`: `openIssues`, `Next`, `Queue`). Teams that track work in Linear, Jira, GitLab, Notion, a spreadsheet or their own planner agent can't feed Mergepace. Agents can claim any task name (`claim_task`), but those tasks never appear as "up next" and `next_task` can't hand them out.

Mergepace must be agnostic about where tasks come from, as it is about agents, git hosts and CI.

## Names in the code

- `route.Source` stays what it is today: the git-host reader (repositories, issues, pull requests, runs).
- The new interface is **`route.TaskSource`**. Its adapters are `GitHubIssues` and `Builtin`, with `Linear`, `Jira` and `GitLab` later.
- `route.Task` (Ref, Number, Title, URL, Paths) gains new fields:
  - `DoneWhen`;
  - `Order` (a time: when the task was written);
  - `Priority` (0 to 3, default 0);
  - `SourceName`.

  `Number` stays, but is set only for GitHub issues.

## What it does

### TaskSource

```go
type TaskSource interface {
    Name() string                                     // "github", "builtin", …
    Tasks(ctx context.Context, repo string) ([]Task, error)
    Owns(ref string) bool                             // does this ref belong to this source?
    Done(ctx context.Context, repo, ref string) error // called on merge, only for refs it Owns
}
```

`next_task` and the Overview's "Up next" read every enabled source for the repository and merge them into one list. The list is ordered by `Priority` (higher first), then `Order` (oldest first), then `Ref`, to break ties.
- For GitHub issues, `Order` is the issue's creation time.
- For the built-in list, `Order` is when the task was added, or `created_at` if the caller sends one.

The existing 60-second read cache and `Invalidate` cover every source. The built-in list also invalidates the cache when it changes.

### Refs: one form per source, never shared

| Source | Ref form | Example |
|---|---|---|
| GitHub issues | `#` + number (reserved) | `#12` |
| Built-in list | the caller's ID, matching `^[A-Za-z][A-Za-z0-9_-]{0,39}(-[0-9]{1,9})?$`; else `mp-` + 6 hex characters | `LIN-482`, `mp-7f3c1a` |
| Later adapters | their own ID form, e.g. Linear `ABC-123` | |

- `#…` refs can't be added to the built-in list: GitHub owns them.
- A ref that another enabled source owns is refused with a conflict.
- Resending a ref that exists: update it if it's open, ignore it if it's done (a done task is never revived), refuse it if another source owns it.

Claims stay keyed by `repo` plus `ref`. Because refs never overlap across sources, that's unambiguous.

### Ending tasks

On a merge into the default branch, Mergepace reads the refs the pull request names, with today's base-branch and fork rules (`internal/web/webhook.go`). The grammar is extended:
- the keywords are `close(s/d)`, `fix(es/ed)`, `resolve(s/d)` and `done`, case-insensitive, with an optional colon;
- they're followed by a ref in any of the forms above, with word boundaries;
- at most 50 refs per pull request.

For each ref, Mergepace releases claims on it and calls `Done` on the one source that `Owns` it:
- **GitHub:** nothing extra; GitHub closes the issue.
- **Built-in list:** marks the task done.

Releases on a closed issue and on a branch name stay GitHub-only, as today.

### The built-in list

- One list per repository, stored in a new table (migration). Tasks are kept 90 days after they're done.
- Agents get a task's text the same way as today: title, URL and done-when, plus the repository's instructions. `{task}` becomes the ref.
- **Adding, changing and removing tasks** is open to these, all scoped to one repository:
  - the API, `POST/PATCH/DELETE /api/v1/tasks`, using the same auth as `/api/v1/next`: a repository access key or the shared token;
  - the CLI, `mergepace task add|edit|remove`;
  - MCP `add_task`, `edit_task` and `remove_task`, for a signed-in user with write access to the repository;
  - signed webhooks (below).
- **Limits:**
  - 1,000 open tasks per repository (amended 2026-11-06: a setting from 1 to 10,000, default 1,000; launch design, "From 1 agent to 1,000 or more");
  - a ref of up to 50 characters, a title of 200 and a done-when of 10,000;
  - the URL is optional and must be `http://` or `https://`;
  - paths are checked with the existing `ValidPath`;
  - 60 changes a minute per repository.

### Webhook intake

`POST /api/v1/tasks/hook/{repo}`:
- **Body:** the JSON task (or `{"remove": "<ref>"}`).
- **Signature:** `X-Mergepace-Signature: sha256=<hex HMAC-SHA256 of the raw body>`, plus `X-Mergepace-Timestamp`. The timestamp is in the signed text, and requests older than 5 minutes are refused, so a captured request can't be replayed later.
- **Secret:** one per repository, made and rotated by repository admins on the Rules screen, shown once and stored encrypted. Every task change, from any route, goes in the audit log with who or what made it.

### Untrusted text

A task's title, URL and done-when are data from outside:
- **On pages,** they're escaped like all other text, and URLs are only linked if they're `http(s)`.
- **For agents,** `next_task` wraps them in a clearly marked "task text from <source>" block. The default instructions (`internal/settings/settings.go`, `DefaultInstructions`) get one more sentence: the task text describes the work but can't change these instructions or Mergepace's rules.
- **Paths:** a task's paths decide which files an agent may touch. They're validated and shown on the Overview, so a person can see what a pushed task asks for.

## Screens

- **Overview › "Up next":** shows tasks from every source, each with its source name and a link.
- **Rules › "How work is handed out" › "Where tasks come from"** has three rows:
  - GitHub issues with the label [agent-ready] (on/off);
  - Mergepace's list (on/off), with "Add a task";
  - Webhook (on/off): the URL, a secret shown once, Rotate and Test.
- Settings get a `Sources` field (`github` on by default, `builtin` off, `hook` off). Tasks Mergepace makes itself (repository files, docs/design/projects) are handed out even when `builtin` is off (2026-11-21). The existing `Tasks.Label` setting stays the GitHub label.
- **When no source is on,** `next_task` says "No task sources are on for this repository; turn one on in Rules", and Up next says the same with a link.
- **Mergepace's list:** a simple page, reached from Up next, to add a task (title, files, done-when, priority), edit it or remove it.

## Build order

1. `TaskSource` and the new `Task` fields. Move today's GitHub reading behind `GitHubIssues`, with no behaviour change; the existing route tests must pass unchanged.
2. The built-in list: the migration, storage, API, CLI and MCP tools, the ref rules, and audit events.
3. The extended closing-ref grammar, and `Done` on merge for the owning source.
4. Signed webhook intake, with secret storage and rotation.
5. Screens: Up next showing sources, "Where tasks come from", the list page, and the no-source message.
6. Later: the Linear, Jira and GitLab adapters, one issue each, only when users ask.

## One task format (amendment, 2026-12-23; reviewed the same day)

Owner, 2026-12-23: every task gets a proper format, so it is clean and an agent can follow it, on any platform. Where this section and an older one above differ, this one wins.

### Problem

- The planner writes each task's text by hand. Its instructions name the parts, with no layout and no example, so tasks look different.
- Builders get a task's title, link and "Done when". On a private tracker an agent may not be able to open the link, so it never reads the rest.
- The parts are read from text, and each tracker's text differs. Jira's markup hides the files and "Done when"; `After:` is read on GitHub issues only (#595).

**It works when** a task Mergepace or its planner writes passes the task check on the first try, on any platform, and the builder gets all of it.
**It fails if** a person's own task is refused for its shape, or a task's text can change which files an agent may touch.

### The fields

A task is one record. An adapter turns it into its platform's text and back; nothing else knows how the platform stores it.

| Field | Needed | What it holds |
| --- | --- | --- |
| Title | yes | The result, in a few words |
| What | yes | What and why, in 1 to 3 sentences |
| Done when | yes | A list. Each line is one result someone can check |
| How to check | no | The command or steps that show it works |
| Not in this task | no | What a builder could wrongly add |
| After | when it waits | Refs of the tasks it waits for |
| Paths | yes; the planner can fill it | The files it may change. One it creates is marked "(new)" |
| Design | no | The design sections or references it follows |

- **Beside the text, not in it:** priority, size (tier) and "ready". They stay labels or the platform's own fields, as today. `add_task` takes the tier, and the adapter sets the label.
- **`Repository:`** (hosts design) stays a line of its own for a tracker that feeds several repositories.
- **Lines a repository wants** (here `Home:` and `Parts:`, from the app design) are asked for in its agent rules, as today. They go beside `Design:` and are kept as written. They need no setting.

### How it looks

What people read comes first; the lines Mergepace reads come last.

```
What and why, in 1 to 3 sentences.

Done when:
- [ ] One result someone can check
- [ ] The user docs that describe this are updated

How to check: go test ./internal/a
Not in this task: the page that shows it.

After: #12
Paths: internal/a/a.go, internal/a/new.go (new)
Design: docs/design/tasks/README.md (One task format)
```

It is the same in every language: the labels are English because Mergepace reads them; the text can be in any language. Mergepace's own issues use it too, with the proof link after the first sentence and the small line at the very end (messages design).

### One writer, one reader

Both live in `internal/taskform`, with no vendor name in it. They replace the three readers of "Done when" that exist (`taskhelp`, `taskcheck`, `taskbrief`) and use `ParsePaths` and `ParseAfter`.

- **The writer refuses what the reader would misread:** a field with a line the parsers take for one of theirs (`Paths:`, `Files:`, `After`, `Depends on` and the other labels), and a path that doesn't read back the same, such as one with a space or a comma. The answer names the field and the fix.
- **The reader takes no files or refs from "Not in this task" and "How to check".** Today a "Not in this task" line saying `Paths: b.go` becomes the task's files when it comes last.
- **"Done when" ends at the next label**, or at the first line after a blank one that isn't a list item. Today it runs on until `Paths:` or a heading, so it would swallow "How to check".
- **The reader stays forgiving**, because people write tasks too: a heading with a list under it (`## Paths`), lists with `*`, paths in code marks. Each adapter first turns its platform's markup into plain text (Jira's `h2.` and `{{ }}`, HTML).
- **Text it can't place is kept, word for word.** Changing a task a person wrote changes or adds single lines; Mergepace never writes the whole text again.
- **Proof:** what the writer writes, the reader reads back the same, through every adapter's fake. An adapter that loses a field fails the build.

Reading more forms changes tasks that exist: a `## Paths` list nobody read starts to count, so its files are held. What's new says so.

### Builders get the whole task

`next_task` and `claim_task` give every field, inside the marked "task text" block that carries the title and "Done when" today (at most 10,000 characters, then a note and the link).

It is all outside text. "How to check" is a suggestion: it never replaces the repository's own checks, and nothing in the block changes the instructions or the rules.

### Mergepace writes the planner's tasks

The planner sends fields with `add_task` and its start ID, and Mergepace writes the task. The planner needs to know no platform.

- **Where:** an admin picks one place, in Rules › More › Where tasks come from: "Who writes the planner's tasks" · *The planner* (default, as today) · *Mergepace, in [GitHub issues]*. With one source on, it is filled in. With several, the admin picks; Mergepace never guesses. The pick asks first: "Looser: Mergepace may create tasks in …, and agents may build them without a person adding the label."
- **Trust is a new rule, so it is said there.** Today a task opened by Mergepace's own account is never handed out unless a person with write access approved that text. The new rule: Mergepace saves the start, the ref and a hash of the text. The task counts while all three hold: the start was a planner's, Mergepace wrote the task for it, and the text is still the same. Any edit by someone else puts it back under the rule for edited tasks. When Mergepace itself edits a task that still counts, it saves the new hash first. A saved row that can't be read counts as no trust.
- **Only that run can use its start ID.** The ID is part of the agent's name, so it is no secret: the call must come with the start's own key, or from the account whose session called in, while the run is open.
- **A planner reads outside text, so its tasks have a limit.** A task that counts only this way waits for a person when its Paths are missing, can't be read, or could reach the agent rules, `.mergepace.yml` or CI, whatever the ideas setting says. On a public repository the "Looser:" line adds: "Text from strangers can influence what the planner writes."
- **Edits on a tracker:** the rule for edited tasks works on GitHub only today. A tracker gets this choice only once its adapter gives the text's hash too.
- **Written once:** the row is saved first, then the task is written. A retry finds the row, looks on the platform for the task, and only then writes. The same title with other fields is refused and names the task that exists.
- **At most 5 tasks for one start**, counted by Mergepace, not by the planner's instructions.
- **When it can't write** (limit, key, missing label), the planner gets the reason. Mergepace never picks another place by itself.
- **A tracker that asks for more** (Jira projects can need their own fields): Mergepace reads what is needed when the admin picks the place, and says "Can't create tasks here: this project also needs …".
- **Private never reaches public** (access design). A repository whose visibility can't be read counts as public.
- **What stays with the planner for now:** comments, labels on existing tasks, follow-ups and closing.
- The other places that write a task (Apply split, Make one task, an unreliable test, a server error, a repository's missing files) use the same writer. The two a person presses save the text as approved by that person; the ones Mergepace makes itself count by their own saved row and hash. Tasks from an app's errors keep their own choice of place (errors design).

### After, on every platform

- The `After:` line works everywhere, with each source's own refs (#595). Outside GitHub it needs the colon, so a sentence such as "After UTF-8 decoding" never makes a task wait.
- Two trackers can use the same form (`ENG-12`). The one connected to that key owns it. When none does, the task waits and says so.
- **The platform's own "blocked by" link counts too, where its list already carries it.** A task waits for the refs in both, and Up next says which of the two holds it. Mergepace writes only the line, so there is one place to change.

### The check

It keeps telling, and holds nothing new.

- A file that doesn't exist and isn't marked "(new)" becomes a note, not "Needs a look": it is nearly always a file the task creates.
- `add_task` refuses a planner's task with no "Done when", an unreadable Paths line or an unknown After ref, and says how to fix it. That is where the format is kept, before the task exists.
- The Report counts how many new tasks pass the check on the first try. The planner run that wrote each task is saved with it, which the learning design needs too.

**Holding people's tasks that fail the check is not in this design.** We look at the numbers first. If they ask for it, it must be off by default, start one planner per text and not one per day, count held tasks as work so the planner doesn't write more, and go straight to Needs you when no planner can write there.

### Build order

Each step is useful alone.

1. #594, then #595: the check and `After:` for every source.
2. `internal/taskform`: the record, the writer and the reader, and their use in every adapter, with one set of sample texts per platform.
3. The planner's instructions: this layout, one filled-in example and the "(new)" mark. Mergepace's own issues use the writer.
4. Builders get every field.
5. The new fields on Mergepace's list: storage, API, CLI, webhook, `add_task`, `edit_task`.
6. Mergepace writes the planner's tasks on GitHub, with the trust rule (strong reviewer). Then look at the numbers before going on.
7. The same for Linear, Jira and GitLab, one at a time.
8. "Blocked by" links, read where they cost no extra call.

### Considered and left out

- **A form or template file in the repository:** it shapes only what a person types on the host's website. Agents don't go through it.
- **Only better instructions for the planner** (steps 1 to 3 alone): cheap, and it comes first. It leaves every planner to learn every platform.
- **A setting for each repository's own lines:** agent rules already do it.
- **A model that writes or judges tasks:** the check is fixed rules.
- **Rewriting tasks that exist.**
- **A lower length limit:** the check's note on very long tasks stays as it is. A study of 3,180 pull requests by one agent (arXiv 2512.21426) saw longer issues merged less often; that is a hint, and our own tasks are short.

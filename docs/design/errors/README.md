# Errors from your app become tasks (design, 2026-12-23)

Owner request (owner, 2026-12-23): use the small helper to improve which errors become issues and what the issues say, and make it a feature for everyone. Decided the same day: the helper may see an error's text only where a team allows it.

> This design amends the Principle "Facts decide; a model only explains and suggests" (AGENTS.md) and the recovery design ("Other uses of the helper"). Where they disagree with this file, this file wins for errors from a team's app. Everything else stays as it was. The words on screen follow `docs/design/messages`, and the pages `docs/design/app`.

## Problem

A team's app hits an error in production. Someone has to see it, write a task, wait for the fix, and remember to look whether it really stopped. Error tools can already find a cause and open a pull request. What is missing is the rest: no clash with other work, the team's own merge rules, and proof after the deploy.

**It works when** an error goes from first seen to fixed and still quiet 48 hours after the deploy, with a person only where the merge rules ask for one. **It fails if** it floods people with tasks, a stranger can steer an agent through an error message, or private data ends up somewhere public.

## What a person sees

- **Team › Connections, "Error tool":** Connect, Test, and the address and secret shown once.
- **Rules, one question, "What should happen with errors from your app?"** *Nothing* (`off`, the default) · *Make tasks, I start them* (`ask`) · *Make tasks and let agents fix them* (`fix`). Going to `fix` shows "Looser:" first. Its fold holds the two other choices: what the helper may see, and where tasks go.
- **The task's page:** first seen, how often, in which version, the helper's notes, and after the deploy the result: "Fixed. Not seen in the 48 hours since the deploy."
- **Today:** only when a person must act.
- **Report:** errors fixed, time from first seen to fixed, and how many came back.

Connecting a tool changes nothing by itself: errors are counted, and the question on Rules says how many tasks they would have made in the last 7 days.

## The loop

1. **An error arrives** from the team's error tool, through a signed webhook.
2. **Fixed rules decide** if it becomes a task (below).
3. **The helper adds notes**, where one is set.
4. **An agent takes the task**, under the same limits, budget and files rules as any other.
5. **After the deploy, Mergepace checks** whether the error stopped (below).

### What becomes a task

| What arrived | Task |
| --- | --- |
| A crash, or an error the tool calls fatal | The first time |
| Any other error | The 3rd time in an hour |
| 5 or more kinds within a minute | One task for all: they likely share a cause |

- At most 10 new tasks a day for a repository. Past that, errors are counted and one line says so.
- A kind that already has an open task makes no second one.
- A kind is named by its type, file and function, or by the tool's own group when it sends one. Never by its text or line number, so a new version keeps it.
- These are the rules for the server's own errors (`docs/server-problems.md`). One shared package holds them for both.

### After the deploy

Mergepace already saves when a commit is deployed (`internal/deploy`). For the pull request that closed the task:

- **Quiet for 48 hours:** the task says it is fixed.
- **Seen again in a version that has the fix, the first time:** the task opens again, says so, and an agent gets it. Without a version from the tool, "seen again" means more than 30 minutes after the deploy finished.
- **Seen again after the second fix:** the task opens again, but no agent starts on it. It is a Needs-you item.
- **No deploy known within 7 days**, or a repository whose deploys Mergepace can't see: the task says "Merged. Mergepace can't see your deploys, so it can't tell if the error stopped", with the step in Setup.

## What the helper does

A fifth use, **Errors** (`helper_uses.errors`), next to the four in the recovery design: the same connection, the same monthly checks, one switch in "What the helper may do". One check for each new kind of error.

| It gives | What Mergepace does with it |
| --- | --- |
| A title and the likely cause, at most 2 sentences | Shown on the task as "Suggested by <helper name>" |
| Up to 5 files to look at | Kept only if they exist in the repository, and shown as a suggestion. They never become the task's files by themselves |
| How bad: broken for everyone, for some, or small | Shown. The order of work follows the facts: how often, how many people |
| "Same cause as" another open error task | This task waits for that one's fix |

- **Waiting is the one place where its answer changes what happens.** It names a task from the list it was given, or the answer is dropped. The task says "Waits for #12: the helper thinks they share a cause", with **Start now**. When #12's fix is deployed and this error stays quiet for 48 hours, the task closes. If the error is seen again, or #12 isn't fixed within 7 days, it is handed out. So a wrong guess costs time and never loses an error. A crash never waits.
- It never decides whether an error counts, never starts an agent, never closes a task, and never touches a merge rule, a limit or a permission.
- No helper, no checks left, or no answer within 30 seconds: the task is made without notes.

### What it may see

| Choice | It gets |
| --- | --- |
| **Names from the code** (`names`, the default) | Type of error, file, function, version, how often, how many people, and the same for up to 20 open error tasks |
| **The error's text too** (`text`) | Also the message, cleaned and cut to 500 characters |

- Only an organization admin sets `text`, for each repository. It shows "Looser:" first and names the helper that gets it. A value Mergepace can't read counts as `names`.
- **Cleaned** means these are replaced before anything is sent: emails, addresses, anything shaped like a key or token, numbers over 4 digits, IDs, and text in quotes. The page says it isn't perfect: "A name or a detail can still get through."
- What a tool sends about people and requests (user, cookies, headers, request body, values of variables) is dropped when it arrives, whatever is chosen. It is never saved, logged or shown.

## An error message can be an attack

Anyone who uses the team's app can cause an error, and often chooses part of its text.

- The text is outside text. An agent gets it inside the marked "task text" block (tasks design, "Untrusted text"), never as instructions.
- The helper's answer is shown as text, escaped, with no links made from it. It is never read as an instruction.
- **A pull request for an error task always needs an approval**, even where a rule lets such a change merge by itself. Stricter rules still win.
- The daily limit holds before anything is started, and the start budget after it, so causing errors can't spend a team's budget.
- The webhook is signed, checked before it is read, at most 64 KB, and limited for each connection. Repeats are counted, not saved one by one. An address that isn't connected answers the same as a wrong signature.
- On a page, in a task and in a log, the text is quoted, and "@" and "#" in it do nothing.

## Where the tasks go

- **Mergepace's own list** (`list`, the default): nothing is written to the repository, and only people with access to it on Mergepace see the text, even when the repository is public.
- **Issues on the code host** (`issues`): an admin turns it on. On a public repository the issue holds names from the code only, never the text, whatever the other choice says. When Mergepace can't tell whether a repository is public, it counts as public.

## Error tools

Each is an adapter on `internal/integration`, in a new area `error_tool`. Nothing outside an adapter names one.

1. **Any tool: a signed webhook.** A short format of our own: `type`, `file`, `function`, `text`, `fatal`, `version`, `environment`, `group`, `people`, `count`, `at`, `url`. Only `type` is needed. Signed as the task webhook is.
2. **Sentry.**
3. **The Mergepace server itself**, for its own errors. When this works, it replaces `MERGEPACE_PROBLEMS_REPO`.

Only errors from the environment the admin picks count. The default is the one the tool calls production, and errors that name none.

## Settings

All follow the levels (server, organization, project, repository), and a stricter level wins.

| Key | Values, strictest first | Default |
| --- | --- | --- |
| `app_errors.act` | `off`, `ask`, `fix` | `off` |
| `app_errors.helper_sees` | `names`, `text` | `names` |
| `app_errors.tasks_in` | `list`, `issues` | `list` |
| `helper_uses.errors` | `off`, `on` | follows the helper, as the other uses do |

## What is kept

Each kind of error: its names, text, counts per day, versions, task and result. The text is deleted 30 days after the kind was last seen, the rest after 400 days. Deleting an organization's data deletes both.

## Never

- Collecting errors ourselves with a library in the team's app. Teams keep their tool.
- Performance problems, logs and uptime.
- One organization's errors used for another.
- Code, comments, or anything about a person sent to the helper.

## Build order

1. The counting rules in one shared package.
2. Settings. 3. Saving errors, and the signed webhook.
4. Tasks from errors. 5. Always an approval.
6. The helper's notes, from names only.
7. The check after the deploy.
8. The connection and the question on Rules. 9. The task's page and the Report.
10. Sentry.
11. The error's text for the helper.
12. Issues on the code host, and Mergepace's own errors.

It is on first for Mergepace's own repository. Other organizations get the choice once 10 of its own errors went the whole way, checked by hand. The server's file says who is offered it (`app_errors.orgs`).

## How we'll know

- How often a waiting error really stayed quiet after the other one's fix. Under 70% over 20 cases, "same cause" goes back to a note that makes nothing wait.
- Error tasks that came back after a deploy: under 10%.

## Left to the builder

Table layout, the exact cleaning patterns as long as the listed kinds are covered, and the exact words within the messages design.

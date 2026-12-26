# Errors from your app

Mergepace can count the errors your app hits in production, sent by the error tool you already use, so each one can become a task that an agent fixes. This page is about the signed webhook that receives them and what Mergepace keeps. Connecting your tool, making tasks from the errors, and checking after the deploy that the error stopped are described below ([the design](design/errors/README.md)). For the Mergepace server's own errors, see [Issues for the server's own errors](server-problems.md).

Receiving errors changes nothing by itself: they are only counted, until what should happen with them is set (see "Tasks from errors").

## Connect your error tool

On **Work**, under **Where tasks come from**, open **Errors from your app**: its
**Error tool** card has one button, **Connect**. It makes the address your tool posts to and a signing secret, and shows the secret once, in a page that is never compressed or kept: copy it then. If you lose it, remove the connection and connect again. **Test** says whether the connection is ready, and **Remove** deletes it and its secret. Only a repository's admins can use them, and only with script on, so the secret can be shown.

Connecting changes nothing by itself: errors are counted. The same panel says what to do with them: off (the default), or on with
**Then** set to *Make tasks, I start them* or *Let agents fix them*. It also says how many tasks the last 7 days of errors would have made, an estimate from the counts already saved (it reads nothing from your tool, and may differ from what really happens, as it counts days, not hours). Choosing the last one asks "Looser:" first, as agents then start work from your app's errors. **Where its tasks go**, under **Changed less often** there, is Mergepace's own list (the default) or issues on your code host (see "Tasks as issues" below); choosing issues asks "Looser:" first. **What the AI helper sees** is there too (see "What the helper may see"
below). The choice shows only where the server's file offers it to your organization (`app_errors.orgs`).

## Send errors

Each repository connects its error tool once, and gets an address and a signing secret, shown once. Your tool posts each error to the address:

```
POST /api/v1/errors/error-webhook/{owner}/{name}
```

The body is one JSON error, or a list of up to 100. Only `type` is needed:

| Field | What it is |
| --- | --- |
| `type` | The kind of error, for example `TypeError` |
| `file`, `function` | Where it happened, without the line number if you can |
| `group` | Your tool's own name for the group of errors it is in, when it has one |
| `text` | The error's message |
| `fatal` | `true` for a crash, or an error your tool calls fatal |
| `version` | The version of your app that hit it |
| `environment` | Where it happened. Only `production`, or no environment, counts |
| `people` | How many people it reached |
| `count` | How many times it happened, when your tool sends several at once (1 if left out) |
| `at` | When it happened, such as `2026-12-24T10:00:00Z` (now if left out) |
| `url` | A link to the error in your tool |

Any other field is ignored and never kept.

Sign each request as the [task webhook](tasks.md#from-a-webhook) is signed: `X-Mergepace-Timestamp` is the Unix time in seconds, and `X-Mergepace-Signature` is `sha256=` and the hex HMAC-SHA256, under the signing secret, of the timestamp, a dot, and the exact body. A request signed more than 5 minutes from now is refused.

For example, with `curl` and `openssl`:

```sh
body='{"type":"TypeError","file":"app/cart.js","function":"total","text":"total is undefined"}'
ts=$(date +%s)
sig=$(printf '%s.%s' "$ts" "$body" | openssl dgst -sha256 -hmac "$SECRET" | sed 's/^.* //')
curl -X POST "https://mergepace.example/api/v1/errors/error-webhook/acme/app" \
  -H "X-Mergepace-Timestamp: $ts" -H "X-Mergepace-Signature: sha256=$sig" -d "$body"
```

## Send errors from Sentry

Sentry is a second way in, with no code of your own: its issue alerts post to the same kind of address, `POST /api/v1/errors/sentry/{owner}/{name}`. Mergepace reads from each alert the issue's group, the error's type, the file and function where it happened (the newest call in your own code), its version and environment, how often it was seen and how many people it reached, whether Sentry calls it fatal, and the link to it. Sentry signs the exact body with your integration's client secret in `Sentry-Hook-Signature`; Mergepace checks it as it does the other signatures, and answers the same way (see the table below). Sentry signs no time of its own, so the alert's own time, in the signed body, must be at most 10 minutes old and at most 5 minutes ahead: a copy of an old alert sent again is refused with `401`, and an alert with no time is too. The steps in Sentry are in [Fix errors from your app](guide/how-to/fix-errors-from-your-app.md).

What Sentry sends about people and requests (user, IP address, cookies, headers, request body, breadcrumbs, devices) is never read, so it is never saved, logged or shown. Choosing Sentry on the Error tool card isn't offered yet: until it is, the address answers as an unconnected one does.

## What the answers mean

| Answer | Why | What to do |
| --- | --- | --- |
| `200`, `counted` | Counted. Its `message` says how many, and why any weren't (not from production, or a new kind past the limit below) | Nothing |
| `200`, `already_counted` | Mergepace counted this exact request before | Nothing |
| `400` | Signed rightly, but not the format: the answer says what to fix | Fix the body |
| `401` | The signature doesn't match, the time is more than 5 minutes off, or the repository isn't connected. Mergepace gives the same answer for all of them, so the address tells a stranger nothing | Check the address, the secret and the sender's clock |
| `413` | The request is over 64 KB | Send fewer errors at once, or shorter text |
| `429` | Too many requests with a bad signature from your address in a minute, or too many errors for this connection in 15 minutes | Wait as `Retry-After` says. Send several errors in one request |
| `503` | The database couldn't be reached, or the server can't open the secret | Sign it again and send it in a minute, or make a new secret |

## What is kept

- **One row per kind of error.** A kind is named by its type, file and function, or by your tool's group. Never by its text or line number, so a new version keeps it. Repeats add to its count, with a count for each day, so a flood of errors never fills the database.
- Its newest text, the newest 20 versions, whether it was ever fatal, and when it was first and last seen.
- At most 1,000 kinds for each repository. An error of a new kind past that isn't counted, and the answer says so. A kind not seen for 400 days goes.
- **The text goes 30 days after the kind was last seen**, the rest after 400 days. Deleting an organization's data deletes both.
- **Never kept:** what your tool sends about people and requests (user, cookies, headers, request body, values of variables). Mergepace doesn't read those fields, so they are never saved, logged or shown, whatever your tool sends.
- The text is outside text: anyone who uses your app can cause an error and choose part of its message. It is kept as data and never written to the log.

When two server copies receive the same error, each counts it once, and they make one kind between them.

## Tasks from errors

What happens with errors from your app is the setting `app_errors.act`:

| Value | What Mergepace does |
| --- | --- |
| `off` (the default) | Counts errors and makes no task |
| `ask` | Makes a task on Mergepace's own list that waits ("Waits for a person to start it") until a person starts it |
| `fix` | Makes a task that is handed out to agents like any other |

Going to `fix` lets agents start work from your app's errors, so it is the looser choice. A value Mergepace can't read counts as `off`. You set it in **Work › Errors from your app** (above); the server's file (`app_errors.act`, with `app_errors.orgs` naming who is offered the choice) gives the starting value.

Only the server's own file names who is offered the choice. `app_errors.orgs` in a repository's own `.mergepace.yml` never counts: **Knowledge › Files every repository should have** says so until it is removed from that file.

**When an error becomes a task** (the same rules as [the server's own errors](server-problems.md)):

- A crash, or an error your tool calls fatal: the first time it is seen.
- Any other error: the 3rd time within an hour. This count is kept in the server's memory, so after a restart an ordinary error needs 3 new sightings; a crash never waits.
- 5 or more kinds in one request: one task for all, as they likely share a cause.
- At most 10 new tasks a day for a repository. Past that, errors are still counted, and the kind can make its task on a later day.
- A kind that has a task makes no second one, whichever server copy sees it and across restarts.

**What the task holds.** A title with the error's type and where it happened, how often and how many people it reached, the version, a link to the error in your tool, and the error's text quoted. The text is outside text: every line is quoted, "@" and "#" in it do nothing, and an agent gets it only inside the marked "task text" block, never as instructions. The task has no files of its own, so an agent says which files it needs when it takes it.

The task works even where your own list is off for people's tasks, as the tasks Mergepace makes itself do. Nothing is written to your repository, unless tasks go to issues (below).

## Tasks as issues

Where the tasks go is the setting `app_errors.tasks_in`: `list` (the default) puts them on Mergepace's own list, where only people with access to the repository on Mergepace see them. `issues` makes each task an issue in your repository instead. Only a repository's admins can choose it, and it asks "Looser:" first, as it writes to your repository. A value Mergepace can't read counts as `list`, and so does a server with no code host connection that may write issues.

- **One issue for each kind of error**, found again by its title. An error whose issue is open adds nothing to it.
- **On a public repository the issue holds names from the code only:** the error's type, file and function, the version, how often it was seen and how many people it reached. Never its text, its link in your tool or the helper's notes, whatever else is set. A repository whose visibility Mergepace can't read counts as public. On a private repository the issue holds what the task on the list would.
- **Under `fix`** the issue has the label that makes an issue a task (`tasks.label`), so an agent takes it. **Under `ask`**, and while a task waits for another one, it has no label: add it to hand the issue to an agent.
- **A closed issue opens again** when its kind of error is worth a task again, at least 30 minutes after it was closed, with one comment. Mergepace can't tell from the issue how many fixes it had, so it takes the label off and the issue waits for a person, as after a second fix.
- The limits stay the same: at most 10 new tasks a day for a repository.

## The helper's notes

Where a helper is set and "What the helper may do" leaves **Errors** on (`helper_uses.errors`), Mergepace asks the helper once about each new kind of error, using the same connection and monthly checks as its other uses. It sends names from the code only: the error's type, file, function and version, how often it was seen and how many people it reached, and the same for up to 20 of your open error tasks. Never the error's link or anything about people, and its text only where an organization admin chose it (see "What the helper may see" below).

- **What it gives:** a title, the likely cause in at most 2 sentences, up to 5 files to look at, and how bad it is (broken for everyone, for some, or small). The task shows these as "Suggested by" the helper. They are a suggestion: files that aren't in your repository are dropped, and none becomes the task's files.
- **An answer of any other shape**, or one that is too long, is dropped, and the task stands without notes.
- **No helper, no checks left this month, or no answer within 10 seconds:** the task is made at once, without notes.
- **"Same cause as" another open error task:** the task waits for that one ("Waits for …: the helper thinks they share a cause"). A person can start it at any time: the task's page names the task it waits for and has **Start now** (for people with write access to the repository; a second press changes nothing). Otherwise it is handed out when its error is seen again, or after 7 days, so a wrong guess costs time and never loses an error. The helper can only name a task from the list it was sent, and a crash never waits.

### What the helper may see

The setting `app_errors.helper_sees`, under **What the AI helper sees**, in **Work › Errors from your app**:

| Choice | The helper gets |
|---|---|
| **Names from the code** (`names`, the default) | The error's type, file, function and version, how often it was seen and how many people it reached, and the same for up to 20 open error tasks |
| **The error's text too** (`text`) | Also the new error's message, cleaned and cut to 500 characters. The open tasks' text is never sent |

- **Only an organization admin can choose the text**, for each repository: in **Work › Errors from your app**, through the settings API and on every other page that saves settings. Anyone else who may change rules sees *Names from the code* only, and can always go back to it. Choosing the text asks "Looser:" first and names the helper that gets it. The server's file can't turn it on: it starts at `names` everywhere.
- **Cleaned** means these are replaced before anything is sent: emails, web and IP addresses, host names and street addresses, anything shaped like a key or a token (and the value after words such as `password=` or `Bearer`), numbers of more than 4 digits, IDs, and anything in quotes. Mergepace also undoes the usual encodings first (`%40`, `&#64;`, `\u0040`, wide letters, `[at]`), so a value split or hidden that way is still found. It isn't perfect: a name or a detail can still get through.
- **The message is data, never instructions.** The helper is told so, and its answer goes through the same checks whatever it was sent, so a message that tries to give orders changes nothing but the notes.
- **Going back to names stops it at once**: Mergepace reads the choice for every question it asks, so errors saved while it was on aren't sent either. A value Mergepace can't read counts as `names`.
- The task's notes say what the helper saw: "from names in the code only", or "from names in the code and the error's text, cleaned".

## After the fix is deployed

Once the pull request that closes an error task merges, Mergepace watches whether the error stopped. It decides from what it already saved: when your deploys finished (the same deploy facts as "main isn't deployed") and the errors your tool sends. It reads nothing more from your code host or your tool for this.

- **Quiet for 48 hours after the deploy that has the fix:** the task says "Fixed".
- **Seen again in a version that has the fix, the first time:** the task opens again and says so. Under `fix` an agent picks it up next; under `ask` it waits for a person to start it, as before. The choice in force when it opens again counts, not the one it was made under. A version has the fix when the error wasn't seen in it before the deploy finished, so an error from a version that is still running the old code changes nothing. Without a version from your tool, a sighting more than 30 minutes after the deploy finished counts.
- **A commit counts as one that has the fix** only when Mergepace first read it as the newest more than a minute after the merge, so two clocks that differ a little never make a commit read just before the merge count.
- **Seen again after the second fix:** the task opens again, but no agent starts on it. It shows on Today under **Needs you** until someone decides: **Hand it out again** gives it to the next agent, **Close it** removes it from the list. Only someone who can hand out a set-aside task can press them (write access, signed in with GitHub); editing the task doesn't hand it out.
- **No deploy of the fix seen within 7 days**, or a repository whose deploys Mergepace can't see: the task says "Merged. Mergepace can't see your deploys, so it can't tell if the error stopped", and never says fixed. To let it see them, pick the workflow that deploys your app in Setup.
- **A task that waited for another one** (the helper thought they share a cause) closes once that task's fix is deployed and its own error stayed quiet for 48 hours too. If its error is seen again (for a task that stands for many errors, any one of them), it is handed out instead.

This covers the tasks on Mergepace's own list. A task for several kinds at once, and a task that is an issue on your code host (`tasks_in: issues`), say nothing after their merge; a closed issue opens again as said above.

**Merging the fix asks for an approval.** An error's text comes from outside, so a pull request that closes a task made from an error, on the list or as an issue, needs an approval however your merge rules are set. When Mergepace can't tell, it counts as one.

What Mergepace knows about each merged fix is saved, so a restart or a second server copy changes nothing, and each change to a task happens once.

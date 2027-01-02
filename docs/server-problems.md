# Issues for the server's own errors

Mergepace can open a GitHub issue when the server itself hits an error, so an agent can fix it before anyone reads the log. It is off until you name the repository that gets the issues. This is for whoever runs or develops a Mergepace server; it has nothing to do with errors in your own repositories.

The server's own errors go the same way in as [errors from your app](errors.md) with tasks as issues: the same rules decide when an error is worth an issue, and the same writer opens it, finds it again by its title and opens it again. `MERGEPACE_PROBLEMS_REPO` is the short way to turn that on for the server itself.

## Turn it on

1. Install the server's GitHub App on that repository, with **Issues: Read and write**.
2. Set `MERGEPACE_PROBLEMS_REPO=owner/name` and restart Mergepace.

It needs the GitHub App and the database (`DATABASE_URL`). Without one of them, the log says what is missing and nothing else changes. To turn it off, take the setting away.

If the repository is public, so are the issues. They hold only words from Mergepace's source code (below).

## Cases for the operator

Every kind of error below also makes a case for the operator, whenever the server has a database, even with no `MERGEPACE_PROBLEMS_REPO`: then there are cases and no issues. The same error seen again moves its open case on; it never makes a second one. A case that can't be saved doesn't stop the issue, and an issue that can't be opened doesn't stop the case; each is tried again in 10 minutes.

A background job that stops (the log line "background job keeps failing") makes a case the same way, one for each job.

A case closes by itself when its error stayed away for 2 days on a newer version of the server. The job that closes them (`operator-error-cases`) runs again in an hour while an error case is open, and doesn't run while none is: a new case starts it.

When GitHub's hourly limit for an installation runs out, that makes one case too: "GitHub's hourly limit for acme ran out. Mergepace makes no calls with it and goes on by itself at 2 Jan 13:00 UTC." It opens once for each time the limit runs out, however many server copies see it, and the operators are told as for any new case. It closes by itself once the limit is back (or, on a server copy that restarted and no longer knows the limit, after 70 minutes, the longest an hourly limit lasts). The job that closes it (`operator-limit-out`) runs when the case opens and when the limit is due to end; it reads nothing from GitHub. The short "too many calls at once" pause opens no case.

## Tasks from reports

With `MERGEPACE_PROBLEMS_REPO` set and the GitHub App installed there, a report someone sent with **Report a problem** can become a Mergepace task in that repository too. On the report's case (`/admin/case/{id}`), press **Make it a Mergepace task**, write a title and what to do, and press **Open the issue**. Without the setting, the case has no such button.

- The case says, before the button, whether the repository is public (anyone can read the issue) or private. Until Mergepace has read it, and whenever it can't, it says public. If the repository became public after the page said private, nothing is sent and the page says so.
- Both boxes start empty: the person's words are never filled in. Mergepace sends nothing that has their login, their workspace's name, a name they sent from their page, the case's address, or 8 or more words in a row from their report or their messages. The page lists what to take out and keeps what you wrote.
- The issue holds only your title and text, with the labels `bug` and the task label, so nothing on it leads back to the case or the person. Agents may take it while its text is what you wrote, if you can write to that repository; otherwise it waits for a person to add the task label.
- The case then links to the issue. Pressing again, on any server copy, opens no second one.
- The operator log gets a line "Made it a Mergepace task", with the issue's number.
- Only someone signed in on the page can do it: no access key, the API or an agent can.

## Weak spots

Most problems don't crash. A feature is on and never does anything, a setting saves and changes nothing, a team waits for a merge that should have happened. Mergepace can look for these in its own work, open a task for each, and check whether the fix helped. It is off until the server's settings file says whose work to count ([weak_spots](guide/reference/settings-file.md#weak_spots)). Nothing leaves your server, unless you name a repository for the tasks.

### Turn it on

1. List your own workspaces under `weak_spots.own` and restart Mergepace. The first run, within a day, counts the last 30 days. A workspace whose admin turned **Help improve Mergepace** off and on again is counted only from the next day (UTC), never a day it was off in.
2. Open **Operator › Weak spots** (`/admin/weak-spots`). **Would have opened a task** lists what the last 30 days would have opened. Compare it with the bugs people filed.
3. When the list is right, set `weak_spots.tasks: true`. It needs `MERGEPACE_PROBLEMS_REPO` and the GitHub App, as above.

### What it looks for

| Kind | Counted when |
| --- | --- |
| `setup_stopped` | A repository reached a setup step and not the next one for 3 days |
| `press_failed` | A form on a repository's page was refused (400, 409 or 422), or one person sent the same one 3 times within a minute |
| `slow_page` | A repository's page took over 2 seconds |
| `promise_broken` | A no-stall check had to free something |
| `stepped_in` | A person merged what Mergepace could have merged for 20 minutes or more, resumed merging, started a builder by hand, or undid a merge |
| `never_acts` | Merge trains, reviewers, planners or recovery had work on 7 of 14 days, and did nothing |
| `disagree` | The history and the Report count a day's merges or trains differently |
| `wrong_default` | Half or more of the workspaces that moved a number or a switch moved it the same way, and at least 3 did |
| `needless_hold` | Merging stopped after a bad merge, a person resumed it, and main stayed green for 7 days |
| `no_effect` | A saved setting isn't the one the engine's settings hold |
| `wasted_run` | A started agent found no task, by reason, or never called in |
| `done_twice` | Two agents' pull requests for one task were open at once |
| `back_and_forth` | Reviews asked for changes 3 times on one pull request |
| `worse_release` | On a day with a new version, one of these was at least 3 times higher than on the same weekday a week before, also as a share, with at least 10 cases |

A pause, a limit, a budget, quiet hours and a team's own failing tests are the team's choice or its own work, so they are never counted.

### When a task opens

Once a day, after the UTC day is over:

- In 3 or more workspaces that are at least 7 days old, or 3 times in one of your own: a task, in the server's own repository.
- In fewer: it stays on the page, with **Make it a Mergepace task**.
- `wrong_default` and `needless_hold` open without the task label: changing a default or a rule is yours to decide.
- At most 3 new tasks a day and 10 open, the most costly first. A problem whose task ended opens no other for 90 days.

A task is written from fixed words only. It never names a workspace, a repository or a person, and gives an exact number of workspaces only from 10 on.

### After the fix

A newer version that started at least 30 minutes after the task was closed counts as having the fix. 14 whole days later, Mergepace compares how often it happened, out of how often it could have, with the 14 days before the task:

- lower by half or more: a comment says by how many percent, and it moves to **Fixed**;
- otherwise the task opens again, once. The second time it opens without the task label and needs you;
- fewer than 30 chances on either side: "Too little use to tell";
- no newer version within 7 days: it says so.

An improver run on the server's own repository also gets the list, once a week, and may suggest new things to look for.

## What makes an issue

| What happened | Issue |
| --- | --- |
| A crash, in a page or in background work | The first time |
| Any other error in the log | The 3rd time in an hour |
| A page or call answered with a server error (`500`, but not `503`) | The 3rd time in an hour, for that kind of page |
| An update from GitHub was lost | The 3rd time in an hour |
| A script of Mergepace's own pages stopped, or the browser refused it, for a signed-in person (below) | The 3rd time in an hour |
| 5 or more kinds of errors within a minute or so | One issue for all: they likely share a cause, such as the database not answering |

- An error that already has an open issue adds nothing to it.
- An issue you closed opens again, with one comment, when a server that started at least 30 minutes after you closed it hits the same error. An older server doesn't open it, because it may not have the fix yet.
- At most 10 new issues a day, for all server copies together. The log says when they are used up.
- It can't tell you the server is down. Use [an uptime checker](hosting.md#good-to-know) for that.

## What an issue says

The log line's own words, the kind of page (`GET /r/{owner}/{name}`), the files and functions it came from, the type of the error, its cause, the version, and how often it happened. It has the label `bug` and the label that makes an issue a task (`tasks.label`), and a `Paths:` line, so an agent can start on it.

- **Cause**: one of a fixed list, worked out from the error's type, never its text: a rate limit (the code host's or another service's), no answer in time, the database, refused (401 or 403), not found (404), another service's fault (5xx), or "not known". The one issue for many kinds of errors at once gives each kind its cause.
- **A background job that keeps failing**: the issue says "in the job" and its name, and its `Paths:` line names the job's own source file (where its code is, or else where it is registered), not the code that runs every job. That one is still listed, as "Logged by".
- The title stays the same for the same error, whatever its cause, so an open issue is still found.

Agents may take a new issue without a person allowing it, while its text is exactly what Mergepace wrote. Change the text, and it waits for you: take the task label off and add it again. These wait for a person to add the task label from the start:

- the one issue for many kinds of errors at once,
- an error in the browser, because anyone signed in can send one,
- an error whose line held something that looked like it came from outside, and
- an issue that was opened before the server had this version.

What merges is decided by the repository's merge rules, as for any pull request.

It never holds the error's own text, an address, a repository's or a person's name, or a secret. Those can be in the server's log, next to the same line.

## Errors in the browser

When a script of Mergepace's own pages throws an error or can't load, the page tells the server once per page view (`POST /client-error`), and the server logs it as an error, so the 3rd time in an hour opens an issue like any other.

What is sent and kept: the script's file name (only one this server serves), the line number, the kind of error (such as `TypeError`) and the page's kind (`GET /r/{owner}/{name}/today`, filled in by the server). The error's own message, the address, the query and the browser's stack are never sent, kept or logged, so a repository's or a person's name can't reach the log this way.

Only a signed-in person's page from this site can send it, at most 10 a minute for each person and 100 for the whole server; the rest is dropped. Errors from browser extensions and other sites' scripts are ignored.

# Stats

Mergepace works out its numbers (time to merge, pull requests, tasks, agent runs) in the background from the events it saved, and pages show "Updated [time]". Design: [docs/design/stats](design/stats/README.md).

## Whether a task passed the check when first listed

When a task is first listed as ready, Mergepace saves with its `task_seen` event whether it passed the task check: `passed`, `failed` or `unknown`. A warning alone counts as passed. `unknown` means a part of the check couldn't run, for example no saved list of the repository's files yet, or an `After:` task that isn't in the ready list; it is never counted as passed. The check uses what Mergepace already read (the ready list and the saved file list), so it makes no extra read of the code host, and the event holds no text from the task.

After a restart a task can get a second `task_seen`. The first one stays the task's result. The Report's **New tasks** card counts them: for the chosen period and the one before, how many of the tasks first listed in it have a first result of `passed`, out of those with `passed` or `failed`. It reads these saved events only, never the code host. With fewer than 20 such tasks it shows the count, not a percentage. A task with `unknown` or no saved result isn't counted.

## Pull requests that ended unseen

If a pull request is no longer open on the code host but Mergepace never saw it merge or close (for example, a webhook was missed), its row ends with the outcome `unknown_end`, at the time Mergepace noticed (the first time; later activity on the pull request doesn't move it, only a reopen does). That day is marked "may be incomplete".

An `unknown_end` row is not corrected if a late `pr_merged` event arrives afterwards. The row keeps `unknown_end` and the day stays marked.

## A new repository with an old name

A new repository can take the name of an older one, and the events saved under that name from before it was created are not its own. The numbers leave them out: waits, breaks and task counts only use events from the time the repository was created on, read from what Mergepace already saved about the repository (no extra read of the code host). While that time isn't known yet (for a moment after a restart), nothing is left out. A renamed or transferred repository keeps its creation time, so it keeps its history. The first refresh after the time is known also deletes the saved rows from before it (pull requests, tasks, breaks, runs, and days before the creation day), once, and the next refreshes make the numbers again from what is left. The creation day itself stays, because part of it is the repository's own.

## Days marked "may be incomplete"

A day is marked when saved events were dropped, or when a pull request ended unseen as above. The page then says "Some events from [day] were lost; its numbers may be low."

Marking days after failed webhook deliveries is not built yet: it waits until the Setup checks report them (#631).

The Report page's history (read from the code host, not these events) keeps each repository's pull requests in memory between reads: a new read asks only for pull requests updated since the last one, and for the files of new or changed ones. The 3-, 7- and 14-day reports share that list. After a restart, or when a read goes back further than the list does, the read is in full.

## Reading the numbers: GET /api/v1/stats

`GET /api/v1/stats?repo=owner/name&days=7` answers one repository's numbers for the last 3, 7, 14 or 30 days (7 when `days` is left out), days running midnight to midnight, universal time (UTC). It needs an access key that works on that repository (or the server-wide key); a key for another repository gets 403. Any other `days` gets 422. Without a database it answers 503: "Wait times and suggestions need a database. Whoever runs this server sets DATABASE_URL." When the database is set but can't be read just now (the server is starting, or the database is down), it answers 503 with `Retry-After: 60`: "Couldn't read the numbers from the database. Try again in a minute."

```sh
curl -H "Authorization: Bearer $MERGEPACE_TOKEN" "$MERGEPACE_URL/api/v1/stats?repo=acme/app&days=7"
```

The Report's JSON (`/replay/{id}/json`) has the same object under `stats`, for its repository and period.

Times and counts are added up over the days first; averages are worked out from those sums, never averaged. The fields:

- `repos`, `days`, `from`, `to`: the repositories counted and the period (`from` and `to` are UTC dates, both included).
- `updated`: when the newest numbers read were worked out (`null` before any).
- `state`: `ready`; `no_data_yet` (nothing worked out yet); `no_check` (Mergepace's check is off, so wait times after a pull request opens aren't known); `few_days` (fewer than 5 agent pull requests ended in the period, so no suggestions; `first_day` is then the first UTC day with numbers, shown as "Counting since …"); `no_database`; `failed` (the database is set but couldn't be read: try again in a minute). `message` says it in a sentence.
- `ended_pulls`: agent pull requests that merged or closed in the period.
- `parts`: each part of a pull request's life (`part`, its `name` on screen): `seconds` in it, times it `started`, `average_seconds` each time, and `share` of all waiting (0 for "Agent working" and "Not known", which aren't waiting).
- `waiting_seconds`: time in every part except "Agent working" and "Not known".
- `biggest_wait`: the waiting part with the most time (`null` when nothing waited).
- `wasted`: `runs_idle` (runs that did nothing: runs that checked in and did nothing, and starts that never checked in) out of `runs` (all runs of the agents in the period; accounts are left out), counted from each agent's saved rows, so they match the Report, the organization page and the Agents page, `tasks_no_pr` (tasks taken that ended without a pull request: `tasks_given_back` plus `tasks_ran_out`; a task counts as having a pull request when an agent's pull request names it, from the claim's start to an hour after it ends, or when one was already open for it) out of `tasks_taken`, `tests_stopped` and `tests_stopped_minutes` (test runs stopped by a newer push, and how long they ran), `prs_redone` (pull requests closed and redone, or reopened), `prs_closed_unmerged` and `time_thrown_seconds` (pull requests closed without merging, and the time on them; they aren't runs that did nothing), `main_breaks` (merges followed by failing tests on main, each counted once; not one whose own commit passed when its tests ran again, which are unreliable tests) and `main_red_after_merge_seconds` (how long main's tests failed from the first of those merges; time several merges share counts once). Every screen that says "merges that broke main" (What to change, Wasted work, Today's This week) uses these two numbers, so they agree. The history report's `report.json` gives the same measure, read from the code host's CI runs, as `default_branch_failing_hours`; its `red_default_branch_hours` is something else, all the time main was red, merge or not (see [Replay](replay.md#how-long-main-was-red)).
- `agents`: the per-agent table, one row per agent (names that differ only in capitals are one agent; accounts are not agents) for the same period and repositories as the rest: `agent`, `tasks` taken, `tasks_given_back`, `prs` opened, `merged`, `changes_asked` (rounds of changes asked on them), `reviews` made, `runs`, `runs_idle` (runs that did nothing) and `usual_merge_seconds` (the usual time to merge, 0 when none merged). Empty when no agent's numbers are saved yet.
- `suggestions`: what to change, problems first. Each has `id`, `kind` (`done`: Mergepace does it; `auto`: Mergepace will make the change itself, see below; `ask`: a person decides), `sentence`, `numbers` (label and value), `why` (when it is shown), and `action`: `open` (a Mergepace page, `link`; the link and `repos` use the repository's name as stored, whatever casing the call gave), `host` (a page on the code host, `host_page` and `host_ref`), `doc` (Mergepace's docs, `link`), `unavailable`, or empty for a `done` suggestion (nothing for you to do). `nothing_to_suggest` is the sentence when there's enough data and nothing to change.
- `may_be_incomplete`: the days whose numbers may be low (see above).

What each number means is in the design: [Sums and averages](design/stats/README.md#sums-and-averages), [Wasted work](design/stats/README.md#wasted-work), [Suggestions](design/stats/README.md#suggestions).

## Many runs did nothing

When more than 10 in 100 of the last 7 days' starts found no task, and there are at least 10 of them, **Today › Needs you** shows "Cut the runs that do nothing". It says how many, which answer they got most often (no free task, enough agents working, or the free tasks' files in use) and the one thing to do about it, with a link to Agents. It reads only what Mergepace saved (the starts and what they were told), so it asks the code host for nothing, and it closes by itself when the share falls to 10 in 100 or under. Finished runs that ask for new work once more at the end are not counted: they cost one call.

## Suggestions Mergepace makes for you

Three suggestions are changes that are never looser and cost nothing, so Mergepace can make them itself, with a notice and Undo (design: [Suggestions that act](design/stats/README.md#suggestions-that-act-amendment-2026-11-07)):

- a file many pull requests changed at once (not a generated file or a lock file such as `go.sum`) is added to `routing.one_at_a_time`, so tasks that change it are handed out one at a time;
- a task 3 or more tasks waited on is handed out first, for 7 days or until it is done. When they waited on a pull request instead, a person gets it reviewed and merged: a pull request is never handed out;
- pull requests kept waiting behind another one in the same folder (rule 21) while "Folders with nothing open first" (`routing.folders_first`) is off: Mergepace turns it back on. Where it is already on, the suggestion shows as `done` ("Mergepace already hands out tasks in free folders first") and still says to keep fewer tasks open per folder, which a person decides. Undo turns it off again at that repository, and Mergepace won't turn it on there again for 30 days.

Mergepace makes one only when all of these hold; where one doesn't, the suggestion shows as `ask`, like every other suggestion (`kind` in the Stats API for one repository, and the Report):

- the suggestion held on two checks in a row, at least 15 minutes apart;
- `suggestions.apply` in force for that level is `auto` (the default) or `try` (`ask` turns this off, and a value Mergepace can't read counts as `ask`);
- a level above doesn't lock the setting it changes;
- no admin changed that setting by hand at that level in the last 30 days;
- the same change wasn't undone at that level in the last 30 days;
- under `try` (where the server offers it), it isn't one of the two that can be switched on and off by day: adding a file to `routing.one_at_a_time` and turning on `routing.folders_first` are tried first, on half of 14 days, and made only if they helped (see below). A task handed out first can't be switched by day: it is still made as under `auto`, and its line says "Not measured".

Until it is made, a suggestion Mergepace will make shows as `auto`. Once made, the Report shows it under **What Mergepace learned** (`#applied`) as "Mergepace did this on [day]: [what it did]." with the numbers behind it and **Undo**, for 7 days; after that the suggestion, while it still holds, shows as `done` ("Mergepace does this: …"). The notice, the digest and the status issue link there while Undo is offered.

**Undo** is for anyone who may change the repository's settings (the same check as on **Merging**); anyone else is told that only the repository's admins can. It puts the setting back as it was before Mergepace's change: the list as it was when nothing else changed it since, otherwise the list without that file (a file a level above keeps can't be taken off here), or the task's earlier end, or off the list; for "Folders with nothing open first", back to what it was (off, or following the level above). It is saved as that person's change in What happened, and because it is a change by hand, Mergepace doesn't make a change to that setting there again for 30 days. After the 7 days there is no Undo: change the setting on **Merging** or **Agents** like any other.

`suggestions.apply` can be set in the server's file ([settings file](guide/reference/settings-file.md#suggestions)) and, by admins, for each organization, project and repository with the settings API. It can be locked, or set to "only stricter": `ask` is the strictest, then `auto`, then `try`. Under `try` Mergepace also tries three numbers (reviewers at once, the most agents at once, the most open pull requests per folder) and the two changes above that can be switched by day, one at a time, on half of 14 days, and keeps each only if it helped; a kept number is looked at again after 30 days. What it does is in the same [settings file](guide/reference/settings-file.md#suggestions) section.

## Flaky tests

A CI job is **flaky** when it failed and then passed on the same commit, with nothing changed in between. A pass on a later commit doesn't count: it may be a real fix.

Every time a workflow run finishes as a passing re-run (attempt 2 or later), on main or on a pull request, Mergepace reads every attempt of the commit's jobs from the code host (GitHub: check runs with `filter=all`). Each job that has a failed (or timed out) attempt before a passing one records one `flaky` event, once per commit and job, even if the delivery comes twice. Cancelled and skipped attempts say nothing, and Mergepace's own check is never counted.

A lost or cancelled runner isn't a flaky test. When every failed attempt of a job before the pass only says the runner failed (GitHub: the annotations "The self-hosted runner lost communication with the server." or "The operation was canceled.", and nothing else), Mergepace records no `flaky` event for that job, so it adds nothing to Stuck now, the flaky issues or the Report. If one failed attempt has any other failure, or its annotations couldn't be read, the job counts as flaky. A red main from a lost runner still stays red.

The `flaky` event has:

- `pr`: the pull request the commit is on, or 0 for a commit on no pull request (main's);
- `detail`: the commit (12 characters), a space, the job's name, and, when the code host names failing tests, ` :: ` and the test names joined by ` | `. On GitHub the names come from the failed attempt's check run annotations (up to 10 per job). Without names, the job is the unit and every text says "matched by job only".

The events are kept longer than the newest events, so a busy repository's flaky tests of the last 7 days stay known.

Stuck now shows each test that was flaky in the last 7 days as a `flaky_test` item (the most often flaky first, at most 10, after every other item; its `since` is when the test last failed), until 10 pull requests have merged since that failure, with how many commits it failed then passed on, how many on main and on pull requests, and a task to copy: "Flaky test: [name] … Done when: it passes 50 times in a row under the repository's own stress check." It only reports: it holds no work, starts no agent and doesn't count as something that needs you (Today folds it under the suggestions, and the digest and "Since you were last here" leave it out), and Mergepace never skips or retries a test. The one thing it does is quarantine: while a flaky test's issue is open, that test's failure on main doesn't count main as red (see [Quarantined tests](ci.md#quarantined-tests)).

#### A task for each flaky test (optional)

Add this to the repository's `.mergepace.yml` on its default branch and Mergepace writes the task for you:

```yaml
flaky:
  issues: true
```

The first time a test (or, where the code host named no tests, a CI job) fails and then passes on one commit, Mergepace opens an issue "Flaky test: [name]" with the commit, the job, a link to the run that passed and "Done when: the test passes 50 times in a row under the repository's own stress check." If the repository's task label exists (spelled with any capitals, the issue gets the label as the code host spells it), the issue carries it, so an agent can pick it up; Mergepace never creates the label for this. When the code host says which file the test is in (a plain path inside the repository), the issue has a `Paths:` line with it. Names are written in plain characters only (anything else becomes `_`), so a test name can't mention anyone or break the text. Without a known file there is no `Paths:` line: add one when you look at it. When the same test is flaky again, Mergepace adds at most one comment a day. If its issue was closed, Mergepace opens that same issue again with one comment, never a new one. It opens at most 10 new issues an hour in one repository.

Mergepace closes the issue of a quarantined test itself once it is fixed (see [Quarantined tests](ci.md#quarantined-tests)), with a comment that says why.

The issue also quarantines the test: while it is open, a failure of only that test on main doesn't count main as red, and the test leaves the quarantine list when the issue closes (see [Quarantined tests](ci.md#quarantined-tests)).

It writes to your repository, so it is off by default and needs the GitHub App's **Issues: read and write** ([permissions](github-app.md)). The issue is a task only where GitHub issues are one of the repository's task sources, so when they aren't, nothing is written too. Without the setting, or without the permission or with issues turned off on the repository, nothing is written and Stuck now still shows the task to copy.

### On the Report

The Report's **Flaky tests** part (shown only when something was flaky) covers the last 7 days, whatever period the Report shows. It says how many tests were flaky and how many runs on main and on pull requests they broke. For each test (the most often flaky first, at most 10) it lists the commits it failed then passed on, those on main and on pull requests, and the time it held agents.

The Report's **Quarantined tests** part (shown only when a test is quarantined) lists each quarantined test, its flaky test issue and how often a failed test run read in the period named it. Mergepace keeps those reads for a week, so a period longer than 7 days counts the last 7.

- **Merging held** counts only a red main: for a flaky failure on main, the time from that commit's `main_red` event to the next `main_green` or `main_fixed` (to now while main is still failing). Pull request runs hold none. A commit is counted once, even when several tests failed on it.
- **Matched by job only** means the code host named no tests, so the CI job is the unit.

### The suggestion

"What to change" suggests fixing the test (or job) that failed and then passed on the most commits, when that is 3 or more: "Test [X] failed [5] times and passed on re-run: fix it, it held agents for [2 h] this week." The Stats API's `suggestions` carries it with `id` `flaky_test`, kind `ask` and action `doc` (a link to this part of the guide).

What to do: copy the task from Stuck now (it says "Done when: it passes 50 times in a row under the repository's own stress check"), and fix the cause. Don't skip the test or add retries: Mergepace never does that for you. Quarantine only stops one failing flaky test from holding up new work; it doesn't fix it.

## Repeated review findings

When reviewers keep asking for the same kind of fix, a line in the agent rules usually stops it. Mergepace reads the blocking findings of each "Review on <SHA>: Request changes" comment from an account with write access: the first `path:line` of each finding (each list item, or each paragraph when there is no list) above its "Follow-ups (not blocking)" heading. Files a finding cites after its own, such as a rule or a design, don't count. It keeps each finding as its file's folder and extension, for example `internal/web/*.go` (`README.md` at the top counts as `*.md`), and nothing else: not the text. Each pull request counts once per pattern, however many reviews or rounds named it: 3 means 3 pull requests. An edited comment, a comment from an account that can't write and an "Approve" comment add nothing. Formal code host reviews don't count yet; nothing more is read from the code host for this.

Findings are kept for 14 days, at most 1,000 per repository (the oldest go first).

### The suggestion

"What to change" suggests a rule when one pattern's findings appear in 3 or more pull requests in 14 days, whatever period the Report shows: "Reviewers asked for the same fix 4 times: make it one of the house rules." (4 pull requests.) Its numbers name the files (the pattern in the most pull requests) and in how many pull requests reviewers asked, and how many other patterns reached 3. The Stats API's `suggestions` carries it with `id` `repeated_findings`, kind `ask` and action `open`: its link opens **Knowledge › Add a house rule** with the files filled in and the pull requests linked, the same panel as Today's **Make a rule** (below). It is shown for one repository at a time.

What to do: read those reviews, write the fix they keep asking for in your own words, and add it as a house rule (or a line in AGENTS.md or CLAUDE.md).

### "Make this a rule?" on Today

The same rule, worked out from the same saved findings, puts one row under Today's **suggestions, no rush**, for people who may change the repository's house rules: "Make this a rule?", the files (the pattern in the most pull requests) and in how many pull requests reviewers asked for changes on them.

- **Make a rule** opens **Knowledge › Add a house rule** with **Only for these files** filled in with that pattern (a check you add then looks only at those files; clear it for every file) and the pull requests linked, newest first, at most 10. You type the rule's words: Mergepace never copies review text into the panel or into what it saves. The address carries only the pattern and the pull request numbers.
- **Not now** hides that pattern on Today for 14 days. It is saved in the database, so a restart or another server copy keeps it hidden. While it is hidden, the next pattern that reached 3 pull requests, if any, takes the row. The Report's suggestion is not hidden. Without a database the row has no Not now.

Nothing is read from the code host for the row: it comes from the findings Mergepace already saved.

With the planner set to **Everything**, the next planner run gets the patterns in its `start_info` data block (`repeated_findings`, see [connector](connector.md)). Later runs get a pattern again only after Mergepace saves another review that names it, even one written before the last run started. Only a run that called in and received the patterns uses them up: a run started while the planner wasn't on **Everything**, one that never called in, and a launcher's test run (which never gets them) don't. It reads the reviews and opens one `idea` issue with the line it proposes; an idea issue from the last 14 days for the same pattern is not opened again. The suggestion never starts a planner on its own, and the planner never edits the agent rules: a person (or the ideas setting) decides.

## This week

The Report's **This week in one line** and the Monday digest's **This week** (see [Daily digest](digest.md)) are worked out from the same stored numbers as the rest of the Report. The line covers the period you picked on the Report (3, 7, 14 or 30 days): its heading says "This week in one line" for 7 days and "Last N days in one line" for 3, 14 and 30. The digest's **This week** always covers the last 7 days, against the 7 before. Each day runs midnight to midnight UTC. How to read the page: [How to read the Report](guide/how-to/read-the-report.md).

The Report shows these numbers, each once:

- **Numbers**: the six headline numbers (merged a day, from start to merged, merged without a fix, runs that did nothing, main was working, biggest wait of finished changes), each against the same number of days before. They are the numbers Today's **Last 7 days** and the digest show, from the same function, so the same days read the same everywhere. **Runs that did nothing** is the runs that did nothing out of all runs, and nothing else: changes that closed without merging are said beside the merged ones ("9 merged, 3 closed without merging"). **Merged** counts every change an agent worked on, whoever opened it; the line under the numbers says how many were opened from an agent's branch or account. With fewer than 5 finished pull requests from agents, the numbers read "Too few yet (N)".
- **More** lines (Report only, from the same stored rows): **Undone within 7 days** (merged agent pull requests that a revert, Mergepace's own or a merged pull request that reverts one, undid within 7 days), **Waited for a person to approve** (the share of merged agent pull requests that waited for people to approve, or had a commit or review from an account that isn't an agent), **Agents busy** (the average agents working against **Most agents at once**, with the free tasks left at the end of the period), **Test minutes per merged pull request** (the period's test run minutes, stopped runs included, divided by merged; shown only where test minutes are known) and **Usage of a merged pull request** (below).
- **Open to merged** (in **Where the time went**, beside **From start to merged**): the middle time from opening to merge of the pull requests from agents merged in the period; "1 in 10 took over" gives the time the slowest 1 in 10 passed.
- **Merge flow** (under **More**, each against the period before; none of it shown with fewer than 5 merges in the period): **From approved to merged** (the median, and what 1 in 10 took over: from tests passed and approved to merged), **Test runs per merged pull request** (test runs on the heads of merged agent pull requests plus the merge trains that ended, divided by merged), **Merging stopped by a failure that wasn't real** (from a failure on main to the first merge after it, when the same commit then passed) and **Green trains that merged nothing** (a train whose tests passed and that ended with none of its pull requests merged; one that merged some doesn't count). They come from saved events, pull request rows and ended trains only. A number that can't be told is left out, never shown as 0.
- **Tasks interrupted** and **Back at work after a limit reset** (under **More**): what runs that stopped early cost. The first is the tasks whose agent stopped before it handed its work in (out of credits, out of time or a crash), how many an agent took again since, and the work lost: the time from each run's last save (a commit it pushed, or its [saved branch](saved-work.md)) to its last call to Mergepace, and all of it when nothing was saved. The second is how long after an account's limit reset its first run called in, the middle one of the period; only a stop that said when the limit resets counts. Each is left out when there is nothing to say. Counting starts with this version.
- **Tasks with attached files (30 days)** (under **Changes merged**): of the tasks handed out in the last 30 days, whatever period the Report shows, how many had a file attached to their text (a screenshot, a Word file…), how many had each type, and how many of those came from someone who can't write to the repository (or whom Mergepace couldn't tell). It counts from the names Mergepace saved when each task was handed out; it opens no file. Today only GitHub issues' own file links count. With no task handed out the line is left out.
- **Usage of a merged pull request** (for people who may see usage): the mean usage of the merged pull requests whose runs all reported, "from 3 of 4 merged". It says "not known" when none of them has its usage known. It is a **More** line and in the Report's Usage part, not in Numbers; the line shows a number only when at least 70% of the period's runs reported usage.
- **Wasted work** (under **Changes merged**): runs that did nothing, tasks given back or run out without a pull request, test runs stopped by a newer push, pull requests redone, pull requests closed without merging with the time on them, and merges that broke main with how long main's tests failed after them. These are the counts described under `wasted` above, so they match everywhere.

The digest's **This week** also shows:

- **Pull requests that needed changes after review**: the share of reviewed pull requests that were asked for changes. A pull request counts as reviewed once it gets any verdict: a review on the code host (approve or request changes), a "Review on <SHA>: Approve" or "Review on <SHA>: Request changes" comment from an account with write access, or an approval through Mergepace (`approve_pr`). "What to change" uses the same count when it says how many pull requests needed changes after review.
- **Runs that did nothing** and **Tasks dropped**: the same counts as **Wasted work**.

The Report's **Tests on main** part in **More** shows how long main's tests were failing in the period, from any workflow, merge or not. It is a different measure from the merges that broke main above (see [Replay](replay.md#how-long-main-was-red)).

The suggestions are in **What to change**, under **Suggestions** on the Report, where the first 3 are open. Until the repository has at least 5 pull requests from agents in the period, it says "Not enough yet" instead of suggestions. The numbers show either way.

The Report's Flow strip names the wait when **Ready → Agent** is its slowest step and no suggestion reads it: with ready tasks waiting now and fewer agents working than the repository's "Fewest", the line under the strip says so and where to check, instead of "Nothing to change here yet." The ready tasks and agents are read from what Mergepace already holds, never from the code host.

## What each kind of reviewer found

Agents › Reviewers lists each [kind of work](guide/concepts.md) that reviews. Its row says how many pull requests the kind read and how many times it asked for a change in the last 30 days: "read 12 pull requests, asked for a change 2 times in 30 days". The first number counts the pull requests Mergepace started the kind's reviewer for (a failed start doesn't count, and a pull request counts once however many commits it read); the second counts the changes the kind asked for with `request_changes`, advice-only ones too. Both come from what Mergepace saved when it happened, so the page reads nothing from the code host and works nothing out again.

A kind that read 50 or more pull requests in those 30 days and asked for no change says so on its panel: "Database read 50 pull requests in 30 days and asked for no change. If you don't need it, press Turn off." Turn off is there for every kind; this only says when it may be worth pressing. It is looser, so it lists what gets looser and asks first.

## Does a kind help builders?

Agents › Builders says, for each [kind of work](guide/concepts.md) that is on for builders, how many of its tasks a review sent back, before and since it was turned on: "before it was on: 6 of 40 tasks sent back; since: 3 of 35 tasks sent back". A task belongs to a kind when it changed a file the kind's patterns match (a kind called only by a label has no numbers), and "since" means its work started after the kind was turned on. Only merged pull requests of the last 90 days that an agent built are counted, and a task counts as sent back when changes were asked on it at least once. A side with under 30 tasks says "Too few to tell yet", with no percentage; a kind with no tasks from before it was on says only what happened since. Everything comes from what Mergepace saved when it happened, so the page reads nothing from the code host and works nothing out again.

# What Mergepace keeps

Mergepace keeps only what it needs to hand out work, decide merges and show
you what happened. This page lists the main kinds of data Mergepace keeps, why, and for how long.
The times are the ones Mergepace uses today; a server's owner can change only
the ones that name a setting.

Mergepace keeps no copy of your repositories. It reads pull requests, issues,
checks, reviews and some files from your code host as it needs them, and saves
the answers for a short time to ask less often. Those answers can hold parts of
your code: see "GitHub's answers" below.

## What happened

| What | Why | How long |
|---|---|---|
| Events: a pull request opened or merged, a check passed or failed, an agent started or stopped, with pull request numbers and the logins or agent names involved, a merged pull request's title (cut to 200 characters), and, with each claim, the agent it came from (such as "Codex", from its sign-in, its worker or the kind of connection that started it, cut to 24 letters) | Today, Work, the report, and "Undo this merge". The title names the card under Merged today, also after a restart; the agent's name says who did the work. Both are kept as text and never followed as instructions or used by a rule | 400 days by default, set by `retention.raw_days` (90 to 730; see the [settings file](reference/settings-file.md)). Changes and actions (merges, settings changed, pauses, agents accepted, access keys, launchers, task list changes) are kept at least 400 days even when `retention.raw_days` is lower |
| Webhook delivery marks (only that a delivery was already handled) | So a redelivered event isn't counted twice | 7 days |
| Fingerprints of handled webhook deliveries that changed something (a SHA-256 only, not the delivery) | So the same delivery sent again changes nothing | 4 days |
| Agent starts: who started which run, and how it ended, the agent a waiting worker said it runs (such as "Codex"), and when its worker last sent a sign of life (saved at most once a minute) | Pace, "Agents seen", stuck work, and giving back the task of a computer that went quiet | 400 days by default, set by `retention.raw_days` (90 to 730; see the [settings file](reference/settings-file.md)) |
| Statistics: the daily numbers, numbers per agent, reviews made on the code host per account, which files change often, what blocked merges | The Stats and Report pages | 90 days (runs of agents: 30 days after they end) |
| GitHub's answers, as they came (the text of pull requests, issues and files Mergepace read, and the lines a pull request changes), with their version marks | So Mergepace asks GitHub only for what changed, and stays within its limits | 24 hours unused. With the GitHub App, also deleted when the account's data is deleted. On a server that signs in with a token, they aren't kept by account, so they go only after 24 hours unused |
| Facts about a commit or a pull request read from GitHub: the paths of the files it changes, and who wrote the commit (never the changed lines) | The merge rules, without asking GitHub again after a restart | 14 days unused. Deleted with the account's data |
| Which files each merged pull request changed (paths only) | Suggesting a task's files from changes that go together | The newest 200 merges per repository. Deleted with the account's data |
| Documents the rules for agents point to (references): their address, title and text, and a newer version waiting for an admin | Giving agents the version an admin accepted | Until the reference is removed or the account's data is deleted |
| Files attached to a task's text, found when the task is handed out: each file's name (cut to 100 characters) and type from its ending, when the task was last handed out, and whether who wrote the text can write to the repository. Never the file itself, its address or its contents | The line naming them on the task's page, and the count on Stats. The names are kept as text and never followed as instructions | 90 days after the task was last handed out, and at most 5,000 tasks per repository: the oldest go first. Deleted with the account's data |
| On a server that counts its own weak spots (`weak_spots` in its settings file; off by default): for each repository and day, how often Mergepace got in the way (setup stopped, a form was refused, a page was slow, an agent started for nothing, a person had to step in, which setting was moved from the server's own and which way: up, down, on or off) out of how often it could have, and the repository's rough type (its size, main language, code host, and whether it has tests or a merge queue). Never who did it, code, titles, comments, the number or text a setting was changed to, a file or branch name, or what anyone typed | So whoever runs the server can fix Mergepace. A problem seen in 3 or more workspaces can become a public task for Mergepace, and so can one fewer workspaces have when whoever runs the server makes one of it. The task holds no name and nothing that leads to a workspace | 90 days. Deleted at once when an admin turns off **Help improve Mergepace** on the workspace's **Workspace** page, and with the account's data. Turned on again, counting starts the next day (UTC): no day it was off in is counted |
| The end of a failing test's log: the last 60 lines of up to 3 failing jobs, with what looks like a secret hidden | So the agent that fixes the failure can see what went wrong | 14 days |
| Errors from your app, if you connect your error tool: type, file, function, text, versions and counts | Making tasks from them | The text: 30 days after the error was last seen. The rest: 400 days |
| Checks of stuck work: the cause found and the steps tried | Working out why work is stuck | Checks: 30 days after they close. Steps tried: 7 days |
| Comments that start with "Decision:", with their text and who wrote them, until someone confirms or dismisses them | Suggesting them on **Knowledge › Decisions** | The newest 100 waiting per repository |
| Short summaries of issues that people outside the repository wrote (up to 2,000 characters), when an agent sorts them | So a person can decide what becomes a task | The newest 1,000 per repository |
| What the security check found, stored sealed | So an admin can look at it and have it fixed | The newest 500 per repository |
| Reviewer approvals Mergepace recorded | The merge rules that need a reviewer | 30 days |
| Requests for changes a kind of reviewer made, with its findings | Holding the pull request until that kind of reviewer or a person approves. The findings are kept as text and never followed as instructions | 30 days. Deleted with the account's data |
| Follow-ups: each item listed under "Follow-ups (not blocking)" in an agent's pull request description, or in a review verdict comment from someone who can write to the repository (its text as written, up to 300 characters, and the file and line it names) | So small follow-ups can be filed as issues without searching comments. The text is kept as data and never followed as instructions | Until it's filed or skipped, then 90 days. At most 1,000 waiting per repository: past that, the oldest are set aside and counted, and deleted 90 days later |
| Green CI statuses a merge decision left out, only because the account that posted them made commits in the pull request (or is an agent's account), with the status name, that account, the pull request and since when (names and logins only) | The Setup row that offers `ci.trusted_statuses`, so a restart still knows what was seen | Until a later read trusts the status or no longer leaves it out. At most 50 per repository: the oldest go first. Deleted with the account's data |
| Merge trains (Mergepace's own, when the code host has no merge queue): the train's number, branch, base and tested commits, and each pull request with its exact head | Landing or ending a train after a restart or on another server copy, without building it again | Until the train ends (one running at a time per repository). The newest 50 ended trains are kept, for their numbers. Deleted with the account's data |
| Pull requests a merge train left out: the number, its exact head, the check that failed when it was tested alone (or a conflict), and Mergepace's reason | So the builder that fixes it still starts after a restart | 7 days. At most the newest 200 per repository. Deleted with the account's data |
| Cases for whoever runs the server: stuck work still stuck 2 hours after recovery's turn (its kind, the repositories and the pull requests or tasks it is stuck on, and since when), and server errors (their kind, a line about them, and the version they were last seen on) | So whoever runs the server sees what needs a person once, even with more than one server copy | Open cases until they close. Closed cases: 180 days. Deleted with the account's data |
| Reports you send with "Report a problem": what happened and what you expected, who sent it, the page's route (never its address) and the server's version, the names on that page only when you ticked the box to send them, and the messages on the report, from you and from whoever runs the server | So whoever runs the server can answer you, and you see the answers in the app. The text is kept as data, is never followed as instructions and never goes in the server's log | Open reports until you or whoever runs the server closes them. Closed reports and their messages: 180 days. Deleted with the account's data (a report about one of its pages) and when you delete your account |
| Fixes whoever runs the server may press for stuck work: the safe action, what it acts on and the pull request or task it is for, since when it is offered, who asked for it or suggested it to your admins and why, and how it ended | So every server copy offers the same fixes, a press asks once, and one server copy does each | While the stuck work is there; one that was asked for or suggested until it ends. Ended fixes: 180 days, and at most the newest 500 per repository. Deleted with the account's data |
| What whoever runs the server did: who, when, what, why, and the workspace or account it was about (an account by its number, never its name or login) | The operator's log, and **Help from Mergepace** (in **Settings › Help and what is new**), where a workspace's admins see what was done in it: when, what and why, never who did it, and for a report only that one was answered, never whose it is or what it says | 400 days. When the account's data is deleted, the action stays, without the account's name. When an account is deleted, the action stays, without the person's name or login |

## Usage

| What | Why | How long |
|---|---|---|
| Usage reports: token counts, and cost and plan use when an agent sends them (never prompts, code or task text) | The usage numbers and limits | 400 days by default, set by `retention.raw_days` |
| Daily usage totals: tokens per repository, agent, role and model | Usage over time | 400 days |
| Budget buckets | Keeping to a usage budget | 8 days |
| Where a renamed or moved repository is now: the account it was in, by its code host and ID (one entry per repository ever renamed or moved) | Keeping its usage when the account it left has its data deleted | Until that account's data is deleted |

## People and settings

| What | Why | How long |
|---|---|---|
| Notifications for a person | The bell and alerts | 30 days, and the newest 500 for each person |
| What a person chose to be emailed, the address they confirmed, and a new address waiting to be confirmed (with a fingerprint of its link, never the link, and how many links were sent that day) | Sending each person only what they chose, to an address that is theirs | Until they change it or delete their account |
| Each confirmation link sent: the address, who asked for it and when | Sending links to one address for at most 3 people a day | A day, or until they delete their account |
| Which notifications and daily digests were emailed to a person (their numbers and when, never the text), their browser's time zone, and how many emails went out that day | Sending each thing once, in their morning, and not too many | 40 days, or until they delete their account |
| Pull requests a person follows | Telling them when it changes | 7 days, if still open |
| Deploy fact, per repository: the newest commit on main, whether it's deployed, and the environment's name and address | The "main isn't deployed" alert | Replaced on every read, and deleted when the account's data is deleted |
| Earlier versions of a setting, at each level | "What changed" and putting a setting back | The last 20 for each setting |
| Who changed a setting, and when | The audit list | 400 days, or until the account's data is deleted (its own entries at the workspace included) |
| The last data read for a repository's pages, one copy per page (today: Today's cards; nothing about who looked) | So after an update, or on another server, the first visit shows the last data at once ("Updated 3 minutes ago · updating") instead of waiting for the code host | Replaced by every newer read, and deleted 30 days after the last one |
| Whether each repository is private, and when Mergepace learned it (from a read of GitHub or a repository webhook) | So "Who gets it?" on the Knowledge page counts the workspace's public repositories the same after an update and on every server. Only what the page says: who gets a private file or rule is still checked with GitHub each time | One row per repository, kept under its new name when it's renamed, and deleted when the repository is deleted, the App is removed from it, or the account's data is deleted |
| When each person last opened a repository's Today page (their account on the code host and the time, nothing else) | "Since you were last here" on Today | 90 days after their last visit to that repository |
| Calls made through your connections: which connection, when, who, and whether it read or wrote (never the content) | Seeing what a connection was used for | 90 days, and at most 100,000 |
| Which repositories each person opened, with their login and access | Sending alerts to the people who work there | 30 days |
| Integration connections for a repository (task sources, notifiers): their options and scope, and their secrets | Working with other tools | Until the connection is removed or the account's data is deleted. Secrets are always stored sealed (on the hosted app, with a key of the account's own): never shown again, logged or sent back. Removed with the account that added the connection |
| Mergepace's own task list: each task's ref, title, address, files, "Done when" and priority, and who or what last changed it | Handing out work for teams that don't track it in GitHub issues. The text is kept as data and never followed as instructions | Open tasks until they're done or removed; done tasks 90 days |
| Decisions for a repository: who recorded each one, its issue, its text (up to 1,000 characters), and who struck it out and when | Decisions for a repository's agents, and the record of what was replaced | Until struck. A struck decision is kept 400 days after it was struck. At most 5,000 per repository: struck ones go first, then the oldest. All are deleted when the account's data is deleted |
| Changes to a repository's own task list in the current minute (only a count) | Keeping to the most changes a minute | One count per repository, started again each minute |
| Tasks you allowed to start although their files line was missing or reached agent rules, CI or the settings file: the task, and the login of the person who allowed it | So an allowed task stays allowed | Until the task's files line changes, the oldest past 1,000 for a repository, or the account's data is deleted |
| Roles given at a workspace, to a person or a group of the workspace's sign-in provider, and who gave each one and when | Showing who can see and change what there | Until the role is removed or replaced, or the workspace is deleted. At most 200 per workspace |
| Review rounds of a task (each "changes asked" that Mergepace acts on), and the **Hand it out again** marks with the login of who pressed it | Setting a task aside after too many review rounds, until a person hands it out again | Rounds: at most 5,000 per repository, the oldest removed first. Marks: at most 1,000 per repository, the oldest removed first |
| Files a person kept for a task with **Use these** on Today (for a task with no Paths line) | Handing the task out with those files | Until the task gets a Paths line, which wins: at most 500 per repository |
| What the helper suggested (a task's files, lines for the person who approves a pull request, changes from the token report, edits to what agents are told), and who applied or skipped it and when | Showing a suggestion until a person decides, and never asking the helper twice | Waiting: the newest 20 of each weekly kind and the newest 200 of the others, per repository. Applied or skipped: 90 days. Deleted with the account's data |
| A deleted group | "Undo the delete" | 30 days, then it is removed |

### What the helper gets for its weekly edits to what agents are told

Once a week, the helper that suggests edits to what agents are told gets:

- what each role is told, and this repository's rules for agents;
- Mergepace's own numbers of how the runs went;
- the facts Mergepace worked out about your code, the same lines builders and
  reviewers get under "About this repository's code": the main languages, the
  names of the main folders, where tests are, and in which folders reviews most
  often asked for changes, with the number of pull requests.

Nothing else: no code, file contents, titles, comments or logs. When you turn
off what agents get under **Knowledge** › **Your code**, the helper doesn't get those facts either.

Added text for builders that names a command to run, a path that isn't in the
repository, or approving, merging, permissions or secrets is never tried by
itself, even where the AI helper is set to "Yes, and try others". It waits for you, and its
row on **Knowledge** says why.

## Sign-in and access

| What | Why | How long |
|---|---|---|
| Your sign-in on this server | Showing you your repositories | Until 2 hours without use, at most 12 hours (8 hours when GitHub's token ends first) |
| On a server that offers signing in with another code host, such as GitLab: that sign-in's access and refresh tokens, encrypted | Reading what you may do in your repositories there, as you | As long as your sign-in on this server |
| A connected GitLab group: its name, the repositories picked, who connected it, and that person's access and refresh tokens for it with a key for its webhooks, all three encrypted | Reading those repositories and acting there | Until the group is disconnected, its workspace is deleted, or the account that connected it is deleted |
| Who owns a workspace's connected accounts and who can write to its repositories, as GitHub or GitLab last said: login, account number, and how many repositories (never which) | The People tab, for those who may give roles | Until it is read again; deleted when one of the accounts is disconnected or the workspace is deleted |
| The groups a company's sign-in told of: their ID and name, never who is in them | Picking a group to give a role to | The last 500 seen, until the company sign-in is changed or removed |
| The groups your last sign-in with a workspace's company sign-in carried: their IDs, at most 50, never shown on any page | Telling, after your sign-in ends, whether a group still gives you a role there, so a document connection you signed in for stops once you've left | Until your next sign-in with the company replaces them, the company sign-in is changed or removed, the workspace is deleted, or you delete your account |
| Where a company keeps its people in sync: each person's ID, user name and shown name, their groups, and whether they are on; and the key it calls with, as a hash | Roles that follow the company, and signing out who left | Until sync is turned off, or the company sign-in is changed or removed. Of someone the company removed, only the ID |
| The connector's sign-in (refresh) and what you allowed | So an agent app stays connected | 30 days for a refresh, 30 days for what you allowed |
| Your account: its ID, your GitHub user ID and login, where you're signed in (browser and system, agent app name) | **Settings › How you sign in**: **Sign out** on another browser's row ends only that one, **Disconnect** on an agent app's row ends only that app's sign-in, and **Sign out everywhere** ends them all | Until you delete your account |
| Your sign-in methods: for each, the sign-in it is (GitHub, or your workspace's own), the stable ID that sign-in gives you (never an email), the name it shows and when it was linked. At most 10 | Finding your account when you sign in, and **Sign-in methods** under **Settings › How you sign in** | Until it's unlinked, or you delete your account |
| Each link, unlink and move of a sign-in method: what it was, the name it showed, when, and when its notice was shown | Telling you on your next sign-in, so a link you didn't make doesn't go unnoticed | 400 days, at most the newest 100 per account, or until you delete your account |
| Invite links: the role and the workspace they're for, who made each one and when, and the account that accepted it (never the link itself, only a fingerprint of it). For one sent by email, also the address, encrypted, and for a day that you sent one | Giving the role to whoever opens the link | A link works for 7 days. The address is deleted as soon as the invite is used or withdrawn, and within about an hour once it expires. Once a link is used, withdrawn or expired, it's removed the next time a link is made there after 30 days, and when the workspace or its data is deleted |
| Access keys for agents and workers | Letting a program call Mergepace | 90 days, or until cancelled |
| The computers workers waited from: each computer's name, its agent, its role, the command that starts it again and when it was last here, by the ID of its access key (never the key itself, never an address). Saved at most once a minute for each computer | Listing a computer that left under **Agents › Computers**, with how to start it again | A day after it was last here; sooner when its access key ends, or its repository or workspace is removed |
| Task webhook secrets (the signing secret of each repository's task webhook) | Checking the signature of each task the webhook sends | Until it's rotated or the account's data is deleted. Always stored sealed (on the hosted app, with a key of the account's own): never shown again or logged, and deleted with the account's data |
| Launcher secrets (for example a webhook's signing secret) | Starting agents | Until the launcher is deleted. Those set at a workspace are deleted at once when the App is uninstalled from its account. Always stored sealed (on the hosted app, with a key of the account's own): never shown again, logged or sent back |

### Delete your account

Signed in with GitHub, open **Settings** in the app bar and press **Delete your account**. Mergepace lists what goes
and asks you to type your GitHub login before the last button works. It needs
a sign-in less than 10 minutes old in this browser: with an older one, the
button takes you to sign in first. Then:

- the agent connections you added (how your agents start) and their secrets go first (the secrets are
  deleted, never handed over to anyone). Mergepace finds them by your GitHub
  account, so changing your login doesn't hide them and whoever takes your old
  login can't delete them. Connections added before Mergepace kept the account
  are found by your login, only while GitHub says it's still yours. Any others
  under your login are named on the confirmation when they're in repositories
  you can open (the rest are only counted): if they're yours, remove them on
  the repository's Agents page first (the confirmation links to it). A repository in an organization that requires single sign-on
  counts as one you can't open until you authorize your sign-in for that
  organization on GitHub; then reload the page to see its connections named. When Mergepace can't check which repositories you can open, it
  names none: reload the page to check again. Ones added under a login you had before can't be
  found: remove them on each repository's Agents page first too;
- the integration connections you added go with their secrets (deleted, never
  handed over). They're found by the account that added them, so a changed
  login doesn't hide them;
- the access keys you made, including the ones your connections use, are
  cancelled: agents using them are refused from their next call, on every
  server copy, and the tasks they and your own connector sessions held are
  given back at once, so other agents can take those files (the page after
  deleting says how many);
- your sign-ins go: on this server, in the agent apps you connected and on
  the computers where you signed in from the command line (`mergepace login`;
  within a minute everywhere);
- a CI connection you asked Mergepace to add, if it isn't added yet, isn't added;
- your notifications and the pull requests you follow go;
- invite links you made that are still open are withdrawn, so nobody can
  accept them any more (whoever opens one is told it was withdrawn); invite
  links you accepted no longer name your account (they stay used, so they
  can't be accepted again), and those you made show "a deleted account" as
  who made them;
- the audit list says "a deleted account" wherever it named you: who did
  something, who was given a role, and who made an invite link;
- references you added (documents the rules for agents point to) stay, with
  what Mergepace read of them, but no longer record that you added them.

History keeps what happened (who paused, saved settings, accepted an agent,
said CI is fixed, added a connection or an integration…), with "a deleted account" in place of your
login, so who did what still adds up. If your server runs more than one copy,
the recent history the other copies hold in memory can show your login until it
ages out (newer events push it out, or the copy restarts). Reviews you left on
the code host are the code host's: they stay there under your account there.
Statistics keep your code host account name (the per-account pull request and daily rows, and reviews made on the code host) until they age out after 90 days.
Your login stays only where the merge rules compare it to tell a reviewer from
the builder: in agent names that start with it (like `octo/builder-1`, also in
the list of agents a repository accepted), in tasks held and approvals, and in
the tasks held by agents that used your keys. It also stays on the agent runs
that signed in through your connector, because Mergepace compares it there to notice when a
login passes to someone else. Approvals made with your cancelled keys count
only as the merge rules say for cancelled keys. You're signed out, and signing
in again later starts a new account. Deleting needs the server's database; on a
server without one, nothing about you is kept once you sign out and your keys
expire.

Signed in only with your company, **Delete my account** asks you to type the
name your account shows, and needs a company sign-in less than 10 minutes
old. Your sign-ins and your sign-in methods go, and the roles given to your
account are removed (each workspace's audit list keeps that they were,
naming your account only by its number). Such an account has no keys,
approvals or connections: those need a GitHub sign-in. An account that has a
GitHub sign-in method is deleted signed in with GitHub.

### Deleting everything

When the GitHub App is uninstalled from every repository of an account or
organization, Mergepace keeps that account's settings, groups, launchers,
access keys, claims, usage, stats, follow-ups, own task list, improvement proposals and history for 30 days, in case you add
the App back. Install it again within those 30 days and everything is as you
left it, except launcher secrets set at the workspace:
those are deleted as soon as the App is uninstalled, and the launchers come
back paused. Set each one's secret again, then resume it.

After 30 days, Mergepace deletes all of it. Nothing on GitHub changes.

If an owner is renamed on GitHub, Mergepace keeps the owner's account ID when
the repository is added back under the new name, but only for 7 days after the
repository left the App. After that, the add-back starts fresh.

To delete it at once, press **Delete this account's data** at the bottom
of any repository's **Stop using Mergepace** page. It asks first and can't be
undone. It also deletes the copies of the account's pull requests, issues and files that Mergepace kept to save GitHub calls (kept up to 24 hours unused, see "GitHub's answers" in the table above). On the hosted app, the account's own key for its secrets goes
first, so none of its secrets can be opened again; then each repository's
integration connections and their secrets. The roles given at the workspace go too, and so do their invite links, open, used or withdrawn, and the audit list of who changed what at the workspace. Once the rest is gone, the workspace's own settings and their history go too, as they do 30 days after an uninstall. When another account is connected to the workspace, the workspace keeps its settings for it, and only this account's data goes. The server's audit list keeps that the data was deleted, and who asked. A repository that moves to another account while its data is being deleted keeps its settings, launchers, connections and its history (claims, usage, stats and events); only the rest of the account's data goes. A repository that moved to another account before you pressed the button keeps its history under its old names too, unless another repository now uses that name (then that name's history goes with the account's, as the two can't be told apart). Moves from before late November 2026 aren't covered: Mergepace didn't note old names then. The button appears only when Mergepace has recorded this repository
for your account: it has saved settings for the repository, or your account
deleted this data before. If it doesn't appear, the page says why. If
Mergepace can't confirm your account owns the data, remove the Mergepace app
from your account instead, and Mergepace deletes the data 30 days later. On a
server without the GitHub App (one that signs in with a token), whoever runs
the server can press **Remove** for the account at the bottom of the
**Stop using Mergepace** page, or on the `/admin` page; ask them if you don't. The uninstall steps
are in [How to uninstall the GitHub App](how-to/uninstall.md).

To delete a workspace you made in Mergepace with everything in it, its
owners open **Delete this workspace** on its **Workspace** page. It lists what goes and asks you to type the
workspace's name. You need to own every account connected to it on
GitHub, since each one's data is deleted as described above; otherwise
nothing is deleted, and the page says so. The workspace, its own
settings with their history, its audit list, the roles given in it with
its invite links (open, used or withdrawn) and the people stopped from
its group roles, its connections to accounts and its old addresses go at
once; its repositories' data is deleted in the
background. Nothing on GitHub changes. See [Workspaces and
projects](workspaces-and-projects.md#disconnect-code-or-delete-the-workspace).

## Settings you keep in your own repository

`.mergepace.yml` and the labels and comments Mergepace writes (only when you
turn that on) live on your code host, not here. [Stop using
Mergepace](how-to/stop-using.md) lists what to remove there, and
[Uninstall](how-to/uninstall.md) says what happens when you remove the app.

# Running Mergepace as a GitHub App

As a GitHub App, Mergepace reads each repository with that repository's own
installation token, so no personal token is shared. Each token is made for
that one repository alone (with the permissions the installation has), so it
can't reach the installation's other repositories. Only the list of
installed repositories is read with a token for the whole installation.
Tokens are reused until five minutes before they expire.

**Who can see what.**
- With GitHub sign-in (below), each person sees only repositories they can
  open on GitHub *and* the app is installed on.
- Without it, anyone with the web password (`MERGEPACE_UI_TOKEN`) can replay
  every repository the app is installed on, and make an access key for any
  of them; the pick lists show every installed repository.
- **Access keys** (made on a repository's **Agents** page, with `MERGEPACE_TOKEN_KEY` set)
  each work on one repository only. The optional shared
  `MERGEPACE_API_TOKEN` works on every installed repository; leave it unset
  when you use the app.

Create the app as **"Only on this account"** unless you mean to share it.

## 1. Create the app

GitHub → Settings → Developer settings → GitHub Apps → New GitHub App.

- **Callback URL:** `https://<your Mergepace host>/auth/callback` (for signing in)
- **Setup URL:** `https://<your Mergepace host>/installed`, with **Redirect on
  update** on. After someone installs the app (or asks their GitHub organization's
  owner to), GitHub sends them back here: Mergepace shows the new repository
  at once and the next step of getting started. Without it, GitHub leaves
  them on its own pages.
- **Webhook URL:** `https://<your Mergepace host>/webhooks/github`
- **Webhook secret:** a random string of at least 32 characters; make one with
  `openssl rand -hex 32` and set the same value as `MERGEPACE_WEBHOOK_SECRET`
  (Mergepace refuses to start with a shorter one).
- **Repository permissions:**
  - Actions: read
  - Contents: **read and write**, and Pull requests: **read and write**
    (Mergepace merges the agents' pull requests the merge rules allow; see
    [merge-rules.md](merge-rules.md), "Mergepace merges". With read only,
    nothing is merged and the board lists those pull requests as stuck.
    Write is also used when a repository admin presses a setup button
    such as **Add the usage report** on **Setup**: Mergepace opens a
    pull request from a `mergepace/<change>` branch (for example
    `mergepace/usage-report`) for a person to merge,
    never pushes to the default branch and never merges it. Branches under
    `mergepace/` belong to Mergepace: when one has no open pull request,
    Mergepace moves it to a new change, so work kept on one can be lost.
    Without write,
    **Setup** shows the steps to copy by hand instead)
  - Issues: read, or **read and write** (optional: write is used only to
    create the task label when a repository admin presses **Create the label** on **Setup** or the repository turns on
    `tasks.create_label` (below), and to keep the status issue in repositories
    that turn it on in their own `.mergepace.yml` (see
    [notifications.md](notifications.md), "The status issue on GitHub");
    Mergepace writes nothing else to issues with it. Without it, Set up says
    how to add the label on GitHub by hand; see "Optional permissions"
    below)
  - Metadata: read (also lets Mergepace count the people who can approve pull
    requests, from the repository's collaborators, for the one-person
    warnings; nothing more is needed for it)
  - Dependabot alerts: read, and Code scanning alerts: read (merge rules
    treat alerts they can't read as open)
  - Checks: **read and write** (the merge rules check; with merging, the
    only things Mergepace writes on its own)
  - Commit statuses: read (optional: lets Mergepace see the results of CI
    that reports commit statuses, such as Jenkins or Buildkite, and re-checks
    as soon as one changes; without it, only checks and GitHub Actions
    count)
  - Deployments: read (optional: lets Mergepace tell you when main isn't
    deployed, and lets **Try the app** open a pull request's preview;
    without it, or `deploy.workflow`, that alert never comes)
  - Administration: read and write (optional: lets the "Require Mergepace's check"
    button add the ruleset; Mergepace changes nothing else with it. It also lets Mergepace read the "up to date before merging" rule when it's set through classic branch protection; rulesets are read without it. Without it, that rule counts as unknown and the pace works as before)
  - Actions: **read and write** instead of read (optional: only for the
    start event launcher, which starts a workflow in your CI, and for
    `ci.rerun_failed_on_main`, `ci.rerun_stopped_on_pulls` and
    `ci.rerun_reported_flaky_on_pulls`, which re-run main's failed jobs, a
    pull request's cancelled run, or a pull request's failed jobs after its
    builder reports a flaky test, once; see "Starting workflows (optional)" below before you give it)
- **Organization permissions:**
  - Members: read (only to tell a GitHub organization's admins apart, for
    GitHub organization-wide actions such as "Delete this organization's data"
    and, as organization and project settings arrive, who may change
    them: only the GitHub organization's owners on GitHub. Each read uses the installation token of one of that GitHub organization's
    repositories, as every other read does. Until an installation accepts
    it, nobody counts as that GitHub organization's admin, so those actions stay
    hidden; being a repository admin never counts instead. Everything else
    works without it)
- **Subscribe to events:** Pull request, Push, Workflow run, Issues, Check
  run, Check suite, Pull request review, Issue comment, Repository,
  Dependabot alert and Code scanning alert (shown once those permissions
  are given), Status (shown once Commit statuses is given), and
  Organization (shown once Members is given). Installation events are sent
  to every app. Repository and Organization keep names up to date: a
  repository renamed or moved to another owner keeps its settings, and an
  GitHub organization renamed shows under its new name. Without Organization, a
  renamed GitHub organization's new name shows once the app is given another of
  its repositories, or installed there again.
  Also tick **Branch protection rule** and **Repository ruleset** (shown
  once Administration is given), **Merge group** (only needed with
  `merge.queue`: it lets Mergepace's check run on the commits the merge
  queue tests; see [Merge queue](merge-queue.md)), and **Member**, **Membership** and
  **Team** (shown once Members is given); for an app you already have:
  the app's **Permissions & events** page, then **Save changes**.
  Mergepace saves whether its check is required, each person's access to
  a repository and who can approve there, and these events tell it when
  one changed, so it asks GitHub again only then; see "What the webhooks
  do" below. Without them everything works as before: Mergepace asks
  GitHub again every 5 minutes (every 15 for who can approve).
  Also tick **Deployment status** (shown once Deployments is given;
  optional): it tells **Try the app** when a preview of a pull request's
  commit is being made or is ready, so it opens that preview instead of
  starting the app (see [Previews](qa.md#previews)). Without it, it starts
  the app itself.
  Also tick **Workflow job** (recommended; for an app you already have:
  the app's **Permissions & events** page, then **Save changes**). From
  Workflow run deliveries Mergepace keeps each repository's recent CI runs,
  and from Workflow job deliveries their jobs, so it learns main's state,
  whether main is deployed and how long jobs wait for a runner without
  asking GitHub, which saves
  your API limit; it still asks GitHub about once an hour, and whenever
  deliveries stop for 10 minutes. Without Workflow job everything works as
  before: Mergepace reads the job times from GitHub, at most every 10
  minutes.

Create a private key, a client secret, and note the app ID and client ID.
Keep "Expire user authorization tokens" on (the default).

## Optional permissions

The optional permissions above stay optional: leave them out and
everything else works. Mergepace asks for one only when a choice needs it,
in the step that needs it:

| What it allows | Permission on GitHub | Asked for |
| --- | --- | --- |
| Let Mergepace manage labels | Issues, read and write | when the task label is missing (Getting started's "Where's the work?", or **Setup**'s "Give agents something to do") |
| Let Mergepace keep a status issue | Issues, read and write | when a repository turns the status issue on (**Setup**'s "Tell me on GitHub when something needs me") |
| Open a task for each flaky test | Issues, read and write | when a repository turns on `flaky.issues` (see [Flaky tests](stats.md#flaky-tests)) |
| Let Mergepace start agents in CI | Actions, read and write | once the CI launcher is set up (Agents › Add an agent › In my CI) |
| Let Mergepace open a pull request with the workflow file | Workflows, read and write | on Agents › Add an agent › In my CI, once the file is made: without it, the file opens in GitHub's editor instead |
| Let a GitHub organization's admins delete its data | Members: read (GitHub organization) | on a repository's **Stop using Mergepace** page: until it is accepted, an admin of the repository sees, where **Delete this organization's data** would be, a link to the installation's page on GitHub, where an owner of the GitHub organization accepts it |

Members: read is how Mergepace tells a GitHub organization's admins apart: on
a repository's **Stop using Mergepace** page, **Delete this organization's
data** shows to someone who is an admin of that repository and whom GitHub
also names an admin of its GitHub organization. Being a repository admin alone
never counts. Organization and project settings, as they arrive, follow
the same rule: only people GitHub names owners of the GitHub organization may
change them, and Mergepace asks GitHub again before every change. Until
"Members: read" is accepted, those settings stay read-only and the page says
"Mergepace can't tell who administers GitHub organization acme yet." If GitHub
refuses to say for another reason (for example the GitHub organization requires
single sign-on or limits access by IP address) while "Members: read" is
accepted, nobody counts as its admin either, and the page says to try again
rather than to accept the permission. A personal
account's own settings need no extra permission: only that account's
person may change them.

Only people signed in with GitHub on Mergepace's pages change settings, at
any level. Agent access keys, the server-wide `MERGEPACE_API_TOKEN` and the
connector's sign-in can read settings, but every change sent with one is
refused: "Agents can't change settings. Ask an admin to change them on the
Settings page." Pausing isn't a change of settings: an agent with write
access can still pause everything, and the server-wide key can still pause
all starts. Without sign-in with GitHub (sign-in off, or only the web
password), nobody can be checked as a GitHub organization's admin, so
organization and project settings can't be changed; what is already saved
there keeps applying. Repository settings work as before. With a `GITHUB_TOKEN` instead of the App, Mergepace can't
check anyone's access to a repository, so GitHub organization admins aren't
recognised there; giving that token `read:org` (or, for a fine-grained
token, the GitHub organization's "Members: read") doesn't change that.

GitHub lets an installation accept only the permissions the App itself asks
for. So:

- **The App asks for it, and this installation hasn't accepted it yet:**
  the card's main button is **Allow labels ↗**. It opens this
  installation's own page on GitHub, where GitHub shows the request. Accept
  it, come back, then press **Create the label**, next to it.
- **The App doesn't ask for it** (you left it out when you created the
  App): the card says how to do it by hand on GitHub, with no button that
  would fail. To offer it, add the permission in the App's settings;
  installations then see the request.
- **Mergepace couldn't ask GitHub:** the card offers **Create the label**,
  as before. If GitHub refuses, the card says what to accept, with the
  link.

Mergepace reads what an installation has together with the installation
itself (at most every ten minutes, and again at once when GitHub reports
the permissions were accepted, or when you press **Create the label** or
check again on Set up), and what the App asks for at most every ten
minutes.

Every **Review on GitHub** link on Set up, where a permission is accepted,
opens this installation's own page: for a GitHub organization's repository it is
under the GitHub organization's installations, where an owner of the GitHub organization
accepts it. When Mergepace couldn't read the installation, the link opens
the list of your installations instead.

## 2. Start the server

```sh
export MERGEPACE_APP_ID=123456
export MERGEPACE_APP_PRIVATE_KEY_FILE=/secrets/mergepace.pem   # or MERGEPACE_APP_PRIVATE_KEY with the PEM text
export MERGEPACE_WEBHOOK_SECRET=...
export MERGEPACE_APP_CLIENT_ID=Iv1.abc...           # GitHub sign-in
export MERGEPACE_APP_CLIENT_SECRET=...
export MERGEPACE_PUBLIC_URL=https://mergepace.example
export MERGEPACE_TOKEN_KEY=...     # signs access keys; openssl rand -hex 32
mergepace serve
```

Pages opened on any other address of the server now go to
`MERGEPACE_PUBLIC_URL`, so a proxy in front of Mergepace must pass the public
Host (the address people open) on to it. See "One address" under
[Good to know](hosting.md#good-to-know) in the hosting guide.

Keep the private key and secrets in your platform's secret store, not in the
repository.

## 3. Install it

Install the app on the repositories you want Mergepace to see. Replays and
task routing then work for those repositories only; others answer "The
Mergepace GitHub App isn't installed on this repository."

If you remove the app from a repository on GitHub, its Mergepace page says
"Mergepace was removed from this repository", with an "Add it back on GitHub"
link. Agents there get "Mergepace was removed from this repository on GitHub.
Ask an admin to add it back."

## Starting workflows (optional)

The [start event launcher](launchers/start-event.md) needs the repository
permission **Actions: read and write**. Without it, everything else works,
and that launcher can't start anything (GitHub answers 403, and the start
says to check this permission). `ci.rerun_failed_on_main`,
`ci.rerun_stopped_on_pulls` and `ci.rerun_reported_flaky_on_pulls` (see
[ci.md](ci.md)) need it too. Where nobody set them, they are on by default
only where the App already has it: Mergepace learns that from what GitHub
says with each access token and from its "permissions accepted" event, never
from a read of its own, and without it nothing asks you for it because of
those defaults. Where a person turned one on and it is missing,
GitHub refuses the re-run and a failing main counts as red, as
before, and Set up shows "Re-running main's failed jobs isn't allowed" with a
**Review on GitHub** link to the installation's page, where you accept the
permission (for a GitHub organization's repository, on the GitHub organization's
installations: an owner of the GitHub organization accepts it). The row clears as
soon as GitHub's installation event says Actions: read and write was
accepted, the next time GitHub accepts a re-run, or when the repository
turns `ci.rerun_failed_on_main` off; Mergepace notes it from those events
and GitHub's answer to the re-run, and never reads the permission on a
timer.

Know what you give before you accept it. Actions: read and write allows
much more than starting workflows:

- re-running and cancelling any workflow run, and deleting runs, logs and
  artifacts;
- turning workflows on and off;
- approving workflow runs from outside contributors' forks;
- changing the repository's OIDC subject template.

It can't change code. It applies to every repository the app is installed
on, not only the ones that turned the start event on.

What Mergepace does with it: three calls. One, `POST
/repos/{owner}/{repo}/actions/workflows/{file}/dispatches`, only for a
repository whose `.mergepace.yml` has `launch.start_event: true`, and only
on the one workflow file a launcher names. The only other Actions write
call: `POST /repos/{owner}/{repo}/actions/runs/{run_id}/rerun-failed-jobs`,
once per run, only for a run of the default branch's newest commit, and only
when `ci.rerun_failed_on_main` is on: in `.mergepace.yml`, under **Merging › Tests fail at random** (**Run them again on main?**), or by default where nobody set it (and no lock above holds
it off). The same call,
once per run, is also made for a cancelled or never-started run of an open
pull request's newest commit, only when `ci.rerun_stopped_on_pulls` is on,
and once per commit for the failed runs of an open pull request's newest
commit after its builder reports a flaky test, only when
`ci.rerun_reported_flaky_on_pulls` is on (each set, or on by default as
above). The third: `POST /repos/{owner}/{repo}/actions/runs/{run_id}/cancel`,
only for a merge train that ended without landing (main moved, a pull
request left it, or its tests failed), and only for that train's runs that
are still queued or running on its own `mergepace/train/<n>` branch at its
exact commit: never a run on main, a pull request's or another branch's.
Without the permission the train's CI runs to its end, as before. The same
call is also made when someone presses **Stop this run** on a run a start
event launcher started: once, for that start's own run, only when GitHub
shows it was started from the launcher's workflow file with
`workflow_dispatch` and still runs (see
[launchers/start-event.md](launchers/start-event.md#stop-this-run)). A test
enforces that there are no others. Protect deploy workflows with environments
that need a reviewer, so a started workflow can't deploy on its own.

## Opening the workflow file as a pull request (optional)

**Workflows: read and write** is used for one thing: the **Open the pull
request** button on Agents › Add an agent › In my CI, which commits the launcher's workflow
file (`.github/workflows/mergepace-launcher.yml`) to a `mergepace/ci-workflow`
branch (a later agent's file, `mergepace-launcher-2.yml` and so on, to its own
`mergepace/ci-workflow-2` branch) and opens a pull request for a person to merge. GitHub lets an app
write under `.github/workflows/` only with this permission. Mergepace never
merges that pull request and never writes to the default branch. Without
the permission, everything else works: the button opens the file in GitHub's
editor, already filled in, and the screen says "To open it for you, accept
the Workflows permission" with a link to the installation's permissions page.

Know what you give before you accept it: Workflows: read and write lets an
app change any workflow file in the repositories it is installed on. Mergepace
writes only the one launcher file, and only when a person presses the button.

## What the webhooks do

- **Claims are released when the work is done:**
  - When a merged pull request's branch is in the same repository (not a
    fork), claims on that branch name are released.
  - When an issue closes, claims on it are released. That includes the
    issues a merge closes ("Fixes #12"): their claims are released when
    GitHub closes them, not from the pull request's description.
  - Pull requests closed without merging release nothing.

  Agents no longer have to call `mergepace release` after a merge.
- **Pull request, push, workflow run, issues:** routing forgets
  its cached view of that repository, so the next `mergepace next` sees the
  change at once (otherwise it re-reads at most once a minute).
- **Branch protection rule, Repository ruleset, Member, Membership, Team,
  Organization:** Mergepace saves whether its check is required on a
  repository, each person's access and who can approve there, so a
  restart or another server copy doesn't ask GitHub again. These events
  drop what they may have changed (for one repository, or every
  repository of the GitHub organization; a Team event, every repository of the
  GitHub organization), and the next use asks GitHub. Once both Branch protection
  rule and Repository ruleset events have arrived from a GitHub organization
  (or account) in the last 30 days, whether its check is required is
  saved for up to an hour while its repository is busy and up to 6 hours
  as it goes quiet; the same for access and who can approve once Member,
  Membership and Team events all have. Until all of them have, for 5
  minutes (15 for who can approve), as before. A personal account never
  gets Member, Membership or Team events, so its access answers always keep
  the 5-minute backstop. Organization events drop
  saved access too, but never make it last longer. Before any change someone asks for (an agent claiming a task, a
  person saving a setting), Mergepace still asks GitHub about their
  access, whatever is saved.
- **Installation changes:** cached tokens (every repository's, for that
  installation) and lookups are dropped.
  When the app is removed from repositories (or added back), or a repository
  is deleted, Mergepace checks each repository the delivery names with GitHub,
  and changes only those GitHub confirms; if GitHub can't be read for some,
  the others still change and the delivery answers `503`, so **Redeliver**
  tries the rest.

Deliveries that change something (closing, reopening, labelling or deleting
an issue, closing a pull request, installation changes, deleting, renaming or
moving a repository) act once:

- The same delivery sent again changes nothing and is answered `200`
  "Already handled.". With a database, that holds on every server copy; without
  one, each copy remembers only its own deliveries. Of two server copies given
  the same delivery at once, only one acts. A delivery that failed isn't
  remembered, so **Redeliver** in the app's Advanced settings still works. A
  delivery a server stopped handling half-way answers "Already handled." for
  up to 5 minutes: redeliver it after that.
- A delivery older than 3 days (by the time GitHub wrote into it) changes
  nothing: `200` "Too old to act on; nothing changed." For `issues`,
  `pull_request` closed and installation suspend, that age check alone decides;
  other deliveries rely on the list of handled deliveries plus a check with
  GitHub. A delivery whose own time is more than an hour in the future counts
  as too old.
- A delivery whose contents don't match its event is refused with `400`.
- While Mergepace can't check its database, it changes nothing and answers
  `503`; GitHub's delivery can be redelivered once it's back.

Every delivery is checked against the webhook secret; unsigned or wrongly
signed ones get `401`. An address that sends 20 of those (or deliveries it
can't finish sending) within a minute gets `429` for the rest of that minute,
without its payload being read; correctly signed deliveries never count
toward this. If Mergepace sits behind a proxy, set
`MERGEPACE_CLIENT_IP_HEADER` so each sender's own address is counted, not the
proxy's. `deploy/cloudrun/setup.sh` already sets it. Without `MERGEPACE_WEBHOOK_SECRET` the endpoint answers
`503`. Deliveries over 5 MB are refused, and at most 8 are read at once
(the rest are dropped; GitHub doesn't resend them). A missed delivery only delays routing by up to a
minute: it re-reads GitHub on its own. If the app is reinstalled while a
webhook is missed, Mergepace notices on the next failed token request.

## The server-wide access key

With the GitHub App the server won't start with the server-wide access key
(`MERGEPACE_API_TOKEN`) set unless `MERGEPACE_ALLOW_SHARED_TOKEN=1` is also
set, because that key reaches every installed repository. Even then it can't approve pull
requests. Use per-repository access keys instead.

## Signing in

With the client ID, client secret and public URL set, people sign in with
GitHub instead of a shared web password (`MERGEPACE_UI_TOKEN` is then not
used). Each person sees only repositories they can open on GitHub **and**
the app is installed on: repository pages, replays and the
**Agents** page are filtered per person.

- Signing in may take up to 30 minutes, on GitHub's own pages included. One
  that took longer, was cancelled or couldn't finish comes back to
  Mergepace's Sign in page, which says why; signing in again from there goes
  on to the page you asked for.
- A session ends after 2 hours without use, and at most 12 hours after you
  signed in (8 hours when GitHub's own token ends first). **Settings › How you sign in** lists where you're signed in and has **Sign out** (this browser), **Sign out** on
  another browser's row (just that one) and **Sign out
  everywhere** (browsers, connected agent apps, and sign-ins with GitHub
  still in progress). If you signed in more than 10 minutes ago, Sign out
  everywhere first takes you to GitHub to sign in, then finishes by itself,
  so no one using a browser you left signed in can do it. With `DATABASE_URL` and `MERGEPACE_TOKEN_KEY`
  set they live in the database, so a restart signs no one out and any copy
  of the server knows them. Without a database they live in server memory: a
  restart signs everyone out, and **run one copy of the server** (on Cloud
  Run, set maximum instances to 1), since a second copy wouldn't know the
  first one's sessions.
- Access answers are reused for 5 minutes, so someone removed from a
  repository may still see it for up to 5 minutes. That applies to pages
  and reads only: every change asks GitHub again.
- Each account keeps at most 20 sessions; the oldest is dropped.
- The browser holds only a random session ID. The person's GitHub token stays
  on the server and is never logged.
- Pages read the repository from GitHub with your own sign-in when you
  can open it, so they keep loading on your own hourly limit while the
  installation's is low; merges, starting agents and merge checks always
  use the installation's. If your sign-in can't read it, the installation
  reads it instead. Your sign-in never changes what you may see or do:
  access is checked as before. See [GitHub calls and where to see
  them](#github-calls-and-where-to-see-them).
- Form posts from other sites are refused. Set `MERGEPACE_PUBLIC_URL` to the
  exact address people use. It must start with `https://` (cookies are then
  `Secure` and `__Host-` prefixed); `http://` works only for this machine
  (`localhost`, `127.0.0.1`, `[::1]` or another loopback address, any port),
  for trying Mergepace out.
  With any other `http://` address the server doesn't start and says so: put
  Mergepace behind https and set the address people open.

## Access keys

On a repository's **Agents** page, under **Access keys**, type what the key is for (or keep the name shown) and press **Make the key**. The key is shown once; give it to the agent as `MERGEPACE_TOKEN`.

- It works on that repository only: asking for work, claiming, renewing,
  releasing and listing claims elsewhere is refused.
- It lasts 90 days, then the agent gets "expired" and someone makes a new one.
- It stops working when the app is removed from the repository: at once if
  the uninstall webhook arrives, otherwise within 10 minutes. The agent then
  gets "Mergepace was removed from this repository on GitHub. Ask an admin to
  add it back."
- **An access key follows its maker's access.** When the person who made it loses
  the write access it needs on the repository, the key stops working; the Agents page says "Stopped: … no longer has write access". A repository-owned
  access key (made by an admin) keeps working for 7 days after its maker loses
  admin access, then stops; the Agents page shows the date before that.
- **Keys made before sign-in was turned on stop working.** A key made while
  GitHub sign-in was off names nobody, so no one's access stands behind it.
  Once sign-in is on, it is refused with "This access key was made before
  sign-in was turned on. Make a new one on the repository's Agents tab.",
  and the Agents page shows it as "Made before sign-in: make a new one".
  Nothing is cancelled: turning sign-in off again lets it work as before.
- **Cancel one access key** under **Access keys** on the same page: it lists
  the access keys of repositories you can see, and its maker or the repository's
  admins (whoever runs the server, without GitHub sign-in) can press
  **Cancel**, then **Cancel the key** to confirm. The agent is then told the key
  was cancelled and to make a new one on the repository's **Agents** page. Other
  access keys keep working. Do this when someone leaves or a key may have leaked.
- Access keys are signed, and the key itself is never stored. The server keeps
  only a list of the keys made (repository, who made it, when it expires)
  and which were cancelled. A key works only while it is on that list, so a
  cancelled key never works again. A cancel stops the key at once; it is
  written to the database (`DATABASE_URL`) a few seconds later, and from then
  on it holds across restarts. While the server can't read that list after a
  restart, access keys are refused with "try again in a minute". A key the
  list doesn't have is refused: the agent is told Mergepace has no record of
  it and to make a new one on the repository's **Agents** page. **Without a
  database, the list is kept only in memory: when the server restarts, every
  access key made before stops working, so set `DATABASE_URL` to keep them.**
- A repository can make up to 200 access keys in 90 days. Cancelled keys count
  until they would have expired, so give agents one of the working keys
  rather than making a new one each time.
- Changing `MERGEPACE_TOKEN_KEY` still cancels **all** access keys at once.

## The repository page

`/r/owner/name` is one page per repository you can see. Its top part
refreshes when something changes (and at least every 60 seconds) and stops while the tab is hidden. It shows how many agents are working against the pace
rule's target and why, whether main is green, time to merge, how many tasks
are ready, who is working on what (with time left on each claim), and the
tasks up next with the ones that wait for files in progress. Below it, the
last 7 days (or 3 or 14) are read automatically and refreshed every 6 hours,
with a link to the full report.

Every repository page has four tabs in the top bar, beside the repository
picker, and starts with its tab's name as its title. **Open on GitHub ↗** is
in the account menu. The tabs, in this order: **Today** (`/r/owner/name`, above), **Work**, **Agents**
(`/r/owner/name/agents`: who works here, how much they may do, connections and
access keys), **Knowledge** (`/r/owner/name/knowledge`: house rules, documents,
decisions and your code) and **Merging** (`/r/owner/name/merging`: how careful
to be before a change joins main, and what happens when something goes wrong).
**Report** is the last tab, and **Settings** in the app bar holds what reaches
you, how you sign in, **Setup** and **What changed here**. The Report is at `/r/owner/name/report`. `/` always lists
your repositories. Old addresses lead to the new ones: `/r/owner/name/history`
to the report, `/r/owner/name/settings` and `/settings/merge` to Merging,
`/r/owner/name/rules` to Merging, `/r/owner/name/team` to Agents,
`/connect?repo=owner/name` to Agents, `/replay/<id>` to its repository's
report, `/notifications` to **Needs you**, `/account` to **Settings**, and,
with `?repo=`, `/board` to Today, `/agents` to Agents and `/settings` to
Merging.

On a **public** repository with the app installed, anyone who signs in can
open it on GitHub, so they also see its Today and Agents page: agent names,
tasks and claimed paths. Install the app on public repositories only if
that is fine.

### GitHub calls and where to see them

GitHub lets each installation of the app make about 5,000 API calls an
hour. Mergepace answers what it can from its cache (GitHub doesn't count
those), and keeps the rest for merge checks when the hour runs low. Admins
see this hour's use for the repository's installation in the Report: open
**Tokens**, then **GitHub calls**:

> GitHub calls this hour: 1,240 of 5,000 (merge checks 610, pages 300,
> dispatcher 200, report 130; 700 of them answered from the cache) ·
> 3,760 left until 13:00 UTC.

All repositories of the installation share that limit. When less than a
fifth of it is left, a repository that used more than half by itself waits
for the reset, merge checks included, so the others can go on. Nothing waits
for this while only one repository is active. Each server copy counts its
own calls for it.

With the database (`DATABASE_URL`), every server copy saves its counts
about once a minute, at the turn of the hour and when it stops, so the line
adds up all copies, and a restart or a deploy loses at most about a minute
of counts. The counts hold only the installation's account, who in
Mergepace made the calls and how many (for reads made with a person's own
sign-in, also that person's GitHub login); they are deleted after 48 hours.
When GitHub counted more calls than Mergepace made, the line says so:
another tool is using the same app. Without the database the line shows
this server's own counts since it started.

When you're signed in, a page's read of the repository uses your own
GitHub sign-in, which has a limit of its own, so pages keep loading when
the installation's hour runs low and its calls stay for merges, starting
agents and merge checks. Those calls aren't in the line above: **Report › Tokens**, under **GitHub calls**, shows them on a line of their own (this server copy's).

Each server also writes its counts to its log once an hour (`github: calls
last hour`) and when it stops (`github: calls this hour (stopping)`).

## Getting started, and creating the task label

A person with no repository yet, or whose repository isn't set up, sees
**Get started** on Mergepace's home page: four steps, each done from what
Mergepace already knows, with one button for the next one. It hides itself
once all four are done. With the database it stays hidden after a restart,
with no time limit, once it was seen done. Without the database it comes
back after a restart. After an uninstall and reinstall it comes back either
way, since the saved row is dropped. Help › Setup (`/start`) opens it
again at any time. Until it's done, a repository's **Today** and **Agents** pages say which step is next, and its **Setup** shows that step with
the same button. It shows only with the GitHub App: with a
`GITHUB_TOKEN` instead there is nothing to install, so there is no Get
started.

1. **Where's the code?** Install the app on GitHub. GitHub comes back to
   the Setup URL above (`/installed`), which names the repository just
   installed: one that wasn't in the person's list before, or, when
   Mergepace has no list of theirs to compare with (they just signed in),
   one of that installation's repositories that GitHub lets them open. When
   nothing new is there, it goes to the home page. When an
   GitHub organization's owner must accept first, the page says so and checks
   again every 30 seconds.
2. **Where's the work?** GitHub issues with the task label (`agent-ready`
   unless the repository's settings name another). Mergepace writes nothing
   before the repository allows it: the button opens a new
   `.mergepace.yml` on GitHub already filled in with

   ```yaml
   tasks:
     create_label: true
   ```

   (or, when the file exists, GitHub's editor and the lines to add: just
   `create_label: true` under the file's own `tasks:` section when it has
   one, since a second `tasks:` would make the whole file unreadable. A
   file Mergepace can't read is pointed out first, to fix). Once
   that commit is on the default branch, Mergepace creates the label (the
   app needs Issues: read and write; the step asks for it first when it's
   missing). `tasks.create_label` is off unless a repository's own
   `.mergepace.yml` turns it on; the server's file can't turn it on for
   every repository. Mergepace never deletes or renames labels. Once an
   agent has taken a task, this step counts as done whichever way the work
   was found.
3. **Add an agent:** the Agents page's one line.
4. **Check it works:** the page waits for the agent to connect (its first
   call asking for work, even when there's no task yet), then offers
   **Write a first task** (GitHub's new-issue page, with the label and a
   `Paths:` line for a folder picked from the repository), and opens
   Today once an agent takes it.

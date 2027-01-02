# Hosting Mergepace

Two ways: start a [release](releases.md) on any machine with Docker, to try it
or to run it for yourself, or put it online for a team on Google Cloud Run.

## Start from a release

```sh
docker run -p 8080:8080 -e MERGEPACE_UI_TOKEN=<a password you pick> -e GITHUB_TOKEN=<a token that can read your repositories> ghcr.io/mergepace/mergepace:latest
```

Open http://localhost:8080 and sign in with the password. This is the simple
setup, to look around: one password for everyone, and a restart forgets claims,
approvals and history. To have Mergepace hand out work and start agents, and
keep what it saves, add `-e DATABASE_URL=<a PostgreSQL address>` and
`-e MERGEPACE_TOKEN_KEY=<the output of openssl rand -hex 32>`. For people to
sign in with GitHub, and for merges, connect it as your own
[GitHub App](github-app.md). Put it behind `https` before others use it: the
password and the keys travel with each request.

To stay on one version, use its number in place of `latest`, such as
`:v0.1.1`. Updating: [Releases](releases.md#update).

## On Google Cloud Run

This puts Mergepace online at your own domain (for example
`https://mergepace.example.com`), on Google Cloud Run with a Cloud SQL
database. People sign in with GitHub, and agents ask it for work. It takes
about an hour, most of it waiting for Google to make the database.

**Cost:** about US$53 a month in `us-central1` (November 2026): one copy kept
always on (1 CPU, 512 MiB, about $43) and the smallest Cloud SQL database
(about $10). With Neon's free plan instead of Cloud SQL (step 4b), about $43.
Check Google's price list; it changes.

**What you need:**
- a GitHub organization you own (called `<your org>` below);
- a Google Cloud project with billing turned on;
- a domain whose DNS you can change;
- a terminal with `git` and the GitHub CLI (`gh`), and
  [Cloud Shell](https://shell.cloud.google.com) in a browser.

Run every command from step 1 on inside the `mergepace` folder, and the
Google Cloud ones in Cloud Shell.

---

## 1. Get the code

```sh
git clone https://github.com/mergepace/mergepace
cd mergepace
```

## 2. Pick the address

Pick the address Mergepace will live at, for example
`mergepace.example.com`. The steps below call it `<your domain>`. You point
it at Cloud Run in step 5; until then the GitHub App's test deliveries fail,
which is harmless.

## 3. Create the GitHub App

Open **github.com/organizations/`<your org>`/settings/apps/new** and fill in:

| Field | Value |
| --- | --- |
| GitHub App name | `Mergepace` (or another free name) |
| Homepage URL | `https://<your domain>` |
| Callback URL | `https://<your domain>/auth/callback` |
| Setup URL | `https://<your domain>/installed`, with **Redirect on update** on (after someone installs the app, GitHub sends them back to Mergepace) |
| Expire user authorization tokens | on (the default) |
| Webhook: Active | on |
| Webhook URL | `https://<your domain>/webhooks/github` |
| Webhook secret | run `openssl rand -hex 32` and paste the result; keep it for step 4 |

**Repository permissions** (use exactly these, the same as
[github-app.md](github-app.md) section 1; everything else stays "No
access"):
- Contents and Pull requests: **Read and write**. Mergepace needs both to
  merge. With read-only, nothing merges.
- Actions, Issues and Metadata: **Read-only**.
- Dependabot alerts and Code scanning alerts: **Read-only**. Without them
  the merge rules can't read alerts, treat them as open, and ask a person
  to approve every pull request.
- Checks: **Read and write**. This posts the "Mergepace merge rules" check.
- Commit statuses: **Read-only** (optional: lets Mergepace see the results
  of CI that reports commit statuses, such as Jenkins or Buildkite, and
  re-checks as soon as one changes; without it, only checks and GitHub
  Actions count).
- Deployments: **Read-only** (optional: lets Mergepace tell you when main
  isn't deployed; without it, or `deploy.workflow`, that alert never comes).
- Administration: **Read and write** (optional: lets the "Require this
  check" button add the ruleset; Mergepace changes nothing else with it. It also lets Mergepace read the "up to date before merging" rule when it's set through classic branch protection; rulesets are read without it. Without it, that rule counts as unknown and the pace works as before).

**Subscribe to events:** Pull request, Push, Workflow run, Issues, Check
run, Check suite, Pull request review, Issue comment, Dependabot alert and
Code scanning alert (shown once those permissions are given), and Status
(shown once Commit statuses is given). Also tick **Branch protection
rule** and **Repository ruleset** (shown once Administration is given),
and **Member**, **Membership**, **Team** and **Organization** (shown once
Members is given): they tell Mergepace when whether its check is required,
someone's access or who can approve changed, so it asks GitHub again only
then (without all of them it asks every few minutes, as before; see
[github-app.md](github-app.md), "What the webhooks do"). Also tick **Workflow job**
(optional, recommended: Mergepace then learns how long CI jobs wait for a
runner without asking GitHub; for an app you already have, the app's
**Permissions & events** page, then **Save changes**). Without Pull request review and
Issue comment, reviews only count on the next check, up to 15 minutes later.

**Where can this app be installed:** **Only on this account.**

Click **Create GitHub App**. GitHub may try a test delivery right away; it
fails because nothing is online yet, which is harmless. On the next page:
- note the **App ID** and the **Client ID**;
- click **Generate a new client secret** and copy it;
- scroll down and click **Generate a private key**; a `.pem` file downloads.

## 4. Write down the settings

Run `openssl rand -hex 32` once more for the token key: it signs the access
keys you'll make in step 8. Keep a copy somewhere safe (see
[Backups and restoring](#backups-and-restoring)).

In Cloud Shell, make a folder and create `mergepace.env` there with any
editor (`nano mergepace.env`):

```
MERGEPACE_APP_ID=<App ID>
MERGEPACE_APP_CLIENT_ID=<Client ID>
MERGEPACE_APP_CLIENT_SECRET=<client secret>
MERGEPACE_WEBHOOK_SECRET=<webhook secret from step 3>
MERGEPACE_PUBLIC_URL=https://<your domain>
MERGEPACE_TOKEN_KEY=<token key>
```

`MERGEPACE_PUBLIC_URL` is the one address people use: pages opened on any
other address (such as the `run.app` address Cloud Run gives the service) go
to the same page there ("One address" under [Good to know](#good-to-know)).

Upload the App's private key to the same folder (Cloud Shell's **⋮ →
Upload**) and rename it `app.pem`. Step 5 puts both in Google's Secret
Manager; delete them afterwards. They never go in the repository.

You don't need to set the visitor's address header
(`MERGEPACE_CLIENT_IP_HEADER`): step 5 sets it to `X-Forwarded-For`, so each
visitor's wrong tries count on their own.

## 4b. Database (recommended)

Without a database, a restart forgets agents' claims, approvals and past
replays, and its access keys stop working at each restart: make new ones on
the repository's Agents page (a server with access keys and no database warns
at startup). With one, Mergepace writes claims, access keys, approvals and
settings as they change, and events within 2 seconds. Replays are saved
every 10 minutes and when it stops. It reads them back when it starts.

The database also keeps GitHub's answers to Mergepace's reads (each with
its ETag), so a new copy, after a deploy or a restart, asks GitHub "has
this changed?" from the start, and GitHub's "not changed" answers don't
count against the app's hourly API limit. Copies share these answers.
They take at most 4,000 rows and 64 MiB; the least recently used go first,
and any unused for 24 hours are deleted. They hold only what GitHub
answered (never a token), and an answer read for one installation is never
used for another.

Step 5 makes one for you: the smallest Cloud SQL PostgreSQL, on a private
address only, with daily backups kept 7 days. You set nothing.

To use another database instead (for example Neon's free plan, or any
PostgreSQL 14+):

1. At [neon.com](https://neon.com) (free, no card), create a project in
   region **AWS US East 2 (Ohio)**, near Cloud Run's `us-central1`.
2. Copy the connection string **without `-pooler`** in its host name (the
   direct one). For full certificate checks, change `sslmode=require` at
   its end to `sslmode=verify-full`.
3. Add it to `mergepace.env` as `DATABASE_URL='postgresql://…'`, and run
   step 5 with `DATABASE=none` in front.

That is all. The same address also lets the copy hear about starts offered
by other copies and work passed to it (it keeps one extra connection open
for that), so you set nothing else.

Mergepace reads the database every 10 seconds while it runs, so Neon's free
plan never puts it to sleep while Mergepace is up. Neon's free plan limits
compute time each month, so check its current limit on neon.com: a database
that never sleeps uses it all the time. If the database is unavailable,
Mergepace keeps working from memory and tries to reconnect every minute.
While it is unreachable:

- approvals through Mergepace are refused ("Approve again in a minute"), so
  they don't count until the database is back;
- nothing merges: `can_merge` and Mergepace's own merges answer "not now"
  until Mergepace can read what its other copies merged;
- the Setup checks, the merge check sweep and the status issues wait for it,
  and so do the merge checks, since which copy runs each repository can't
  be told (see [Several copies](#several-copies));
- GitHub is read without the stored answers, so reads cost a little more
  of the API limit (a warning is logged at most once a minute);
- signing in with the web password answers "Couldn't check the password:
  Mergepace can't reach its database right now. Try again in a minute.", and
  signing in with GitHub answers "Couldn't finish signing in: Mergepace can't
  reach its database right now…";
- connector (MCP) calls answer "try again in a minute", and the connector
  doesn't ask anyone to sign in again;
- people already signed in can still read pages for about 2 minutes, then
  are asked to sign in again (a copy can't tell whether they signed out on
  another one). Forms (saving settings, **Allow** on an agent app) are
  refused at once, until the database is back. Once it is, signing in and
  forms work again.

Only if `DATABASE_URL` goes through a pooler (a `-pooler` address, PgBouncer
or another pooler) do you need one more setting: the listening connection
must be a direct address. Set `MERGEPACE_DATABASE_LISTEN_URL` to the direct
one, the same way as `DATABASE_URL`. If you can't use a direct address, set it to
`off`: starts and work passed between copies then reach the other copies
up to 2 seconds later.

## 5. Set up Google Cloud and deploy

In Cloud Shell, copy
[`deploy/cloudrun/setup.sh`](../deploy/cloudrun/setup.sh) into the folder from step 4
and run `bash setup.sh PROJECT_ID OWNER/REPO`. It makes everything below once: a Cloud SQL database
(or uses `DATABASE_URL` from `mergepace.env` with `DATABASE=none`, step 4b), the
secrets, the service (with `MERGEPACE_CLIENT_IP_HEADER=X-Forwarded-For`
already set, so each visitor's wrong tries count on their own), a budget
alert, and a sign-in for the deploy workflow with no stored key. At the end it prints three repository variables to set;
then [5b](#5b-deploy-automatically) deploys every merge to `main`
with the settings below. For a private repository it can't look up the
repository's number itself: run it as `REPO_ID=<number> bash setup.sh …`, or
type the number when it asks. Find it with `gh api repos/OWNER/REPO --jq .id`, or
without `gh`: open the repository on GitHub, view the page source and search
for `repository_id`. If a `legal/` folder with `privacy.md` and `terms.md` sits
beside the script (your own wording: none comes with Mergepace; or point
`LEGAL_DIR` at another folder that holds them), the script also puts them in Secret Manager, mounts them on the
service as files and starts the server with a settings file that sets
`privacy_file:` and `terms_file:` (see
[Good to know](#good-to-know)). Without those two files, a new service's pages
stay off; `--pages` with no `legal/` folder leaves the service's pages as they
are. The settings file is made once and then left alone: to change it, add a
new version of the `MERGEPACE_SERVER_YML` secret and restart the service.
For **Report a problem**, put `MERGEPACE_SUPPORT_URL=` with your support page
or email address in `mergepace.env`, or run the script with
`SUPPORT=help@example.com` in front (the script adds `mailto:` to a bare email
address; see [Good to know](#good-to-know)). Without one, a new service hides the link, and
a re-run keeps the address the service already has. To pay only while
requests run, run it with `CLOUD_RUN_BILLING=request` in front (see
[Pay-per-request hosting](#pay-per-request-hosting)). To check an address
before you use it, run `bash setup.sh --check-support ADDRESS`: it changes
nothing.
To update only the privacy and terms pages and that address later (after
editing the texts, say), run `bash setup.sh PROJECT_ID --pages`, with
`SUPPORT=…` in front to change the address: it needs no `mergepace.env` or
`app.pem` and changes nothing else. With the same texts and address, it makes
no new revision, except while visitors aren't all sent to the latest revision
(traffic pinned or split): then it makes one on every run, as the full script
does. When
you change the address, the script deletes the old `MERGEPACE_SUPPORT_URL`
secret only if it made that secret, nothing else uses it and all traffic goes
to the latest revisions; otherwise it prints the command to delete it. If an
earlier run stopped partway through that change and left the secret behind,
every run prints its delete command while nothing uses it, until you delete
it: delete it once you won't roll back to a revision from before the change.
If the update that changes the address fails, the script puts the old
address back and sends visitors to that revision once it has checked the
address is there; when it can't check, they stay on the revision from before
the run.
While it changes the address, the script tags the revision visitors are on
with `mergepace-held`. If the run stops before it moves visitors, run it
again: it sends them to the newest revision itself once that revision has the
address, and removes the tag. If the newest revision still has no address, it
keeps them where they are and says to run it again with `SUPPORT=…` in front.
If you moved visitors to the latest revision yourself instead, the next run
removes the leftover tag, so a revision you pin later isn't taken for one the
script held.
Running the full script again is safe: when nothing changed, it makes no new
revision of the service. If it can't read the service (no permission, or the
wrong project), it stops instead of putting its placeholder over it. If
visitors aren't all sent to the latest revision because you pinned or split
the traffic yourself, the script leaves that as it is. It ends with a note and
the command that sends them there; until then, every run makes a new revision.

To set the service up by hand instead, see
[Setting up Cloud Run by hand](#setting-up-cloud-run-by-hand).

The service starts as a placeholder: the first deploy from
[5b](#5b-deploy-automatically) puts Mergepace on it, or deploy once by hand
with the commands in its "Build and push the image" and "Deploy to Cloud Run"
steps (`deploy/cloudrun/github-deploy.yml`).

**Point your domain at it:**

```sh
gcloud domains verify <your domain's parent, e.g. example.com>
gcloud beta run domain-mappings create --service mergepace --domain <your domain> --region us-central1
```

Then add the DNS record it prints (a `CNAME` to `ghs.googlehosted.com`). On
Cloudflare, keep it **DNS only** (grey cloud): Cloudflare's proxy cuts
requests off after 100 seconds, and agents' waits are longer. Google issues
the certificate within about an hour.

Open `https://<your domain>/health`; it should say `ok <commit>` (for
example `ok 0123456789abcdef…`). Use `/health` and `/ready` from outside:
Cloud Run answers public paths ending in "z" (`/healthz`) itself. Every page
also ends with "Running <short commit>", linked to that commit on GitHub, so
you can tell whether a merged fix is live yet. With Docker directly, use
`docker build --build-arg VERSION=$(git rev-parse HEAD) -t mergepace .`.

The image also carries the worker for Linux and macOS, on Intel (`amd64`)
and ARM (`arm64`), built from the same commit. That's what the one-line
install on the **Agents** page downloads, so the same line works on a Mac,
a Linux server or a Raspberry Pi-class ARM machine; you add nothing.

While two versions run side by side during a deploy, the older one saves
claims back without their holder (the access key that made them), so those claims
fall back to the old owner rule until they expire (see
[connector.md](connector.md)).

## 5b. Deploy automatically

The workflow template `deploy/cloudrun/github-deploy.yml` (copy it to
`.github/workflows/deploy.yml` in your copy) deploys `main` to Cloud Run after the `ci`
workflow's six test jobs on `main` (`test (web-1)` to `test (web-4)`,
`test (sim)`, `test (rest)`) pass on it. It deploys only the newest commit on `main`, one
deploy at a time, and comments on the merged pull request it deploys. It
signs in to Google with GitHub's identity token, so no key is stored.
Each new version starts with no traffic, under the tag `next`. Once Cloud
Run has it ready, the workflow tries it on its own address (`/ready` and
`/health` must name the commit, and `/healthz/deep` must answer 200: the
database, the GitHub App and the error count), and only then moves the
traffic to it. For 5 minutes after that it checks `/healthz/deep` on the
public address every 30 seconds; three failures in a row move the traffic
back to the version that ran before, and the comment on the pull request
says so. A failed deploy or smoke check leaves the previous version
running. While the new version is tried, old and new both run for a few
minutes, as in any Cloud Run deploy. The step that moves the traffic also
removes the tag `next`, and a version that fails before it gets the traffic
loses the tag at the end of the run: Cloud Run keeps a tagged version's
minimum copy running even with no traffic, so a tag left behind keeps a
spare copy running, costing money and holding database connections. The
first deploy of a new service gets the traffic at once (there's nothing to
move back to).
A deploy from before this change may have left a spare copy running. Stop
it by removing the tag:
`gcloud run services update-traffic SERVICE --region REGION --remove-tags next`.
It runs on GitHub's `ubuntu-latest`; to use another runner, set the repository
variable `DEPLOY_RUNS_ON` to its label in JSON, with the quotes (for example
`"ubicloud-standard-2"`).
A merge that changes nothing the server is built from isn't deployed: only
tests, `testdata`, design docs, `site/`, `.github/`, Markdown in `docs/` (except
`docs/guide/`) and the top-level `README.md`, `AGENTS.md` and `SECURITY.md`.
The workflow compares it with the commit the service reports as running, and
deploys whenever it can't tell.
Running the workflow again for the commit that already runs does nothing
("already running").
A deploy starts new copies while the old one still runs, and a new copy
starts from what the database keeps (step 4b): the answers from the git
host with their ETags, each repository's open pull requests and tasks, the
prerequisites read as closed, the Setup rows and the merge-check sweep's
last checks. So a deploy costs a busy repository few calls to the git host,
and `DEPLOY_MIN_GAP_MINUTES` isn't needed with the database. A test measures
it (`cmd/mergepace/restart_cost_test.go`): with 6 repositories, each with 5
open tasks and 4 open pull requests, a new copy's first 5 minutes cost 27
calls more than a copy that was already running (75 against 48); started on
an empty database the same copy costs 153 more. Calls the git host answers
with "not modified" aren't counted, as the limit doesn't count them. The
test covers the Setup checks, the router's reads (tasks, `After:` lookups,
open pull requests, finished CI runs) and the answers kept; the merge-check
sweep's first round comes within a minute of start; what keeps a restarted
copy from listing early is each repository's saved pace, so they add nothing
at start.
Without the database each deploy starts fresh copies whose cached GitHub
answers are empty (about 150 more calls than a running copy for the same 6 repositories), so on a
busy repository frequent deploys use up the GitHub App's hourly API limit:
there, set the repository variable `DEPLOY_MIN_GAP_MINUTES` (for example
`30`): a merge less than that long after the last deploy isn't deployed
then; the next deploy run after the gap (another merge's, or the scheduled
run at :07 and :37) ships the newest `main`. The deploy never waits on its
runner, so a self-hosted runner that also runs `main`'s tests isn't held up.
GitHub doesn't always start scheduled runs, so the last merge of a quiet
spell can wait for the next one. Changed secrets are picked up by a
new revision, not by a deploy: see "Changing a setting" under
[Good to know](#good-to-know).
To turn it on:

Before you start:
- Environments need a public repository, or GitHub Team or Enterprise for
  a private one (Pro for a personal account). On GitHub Free they can't be
  turned on while the repository is private: make it public first, or move
  the organization to Team.
- Protect `main` first: require a pull request and the four `test (...)` checks, block
  direct and force pushes, and don't allow bypassing. Whatever reaches
  `main` gets deployed, including its own `ci.yml`, so changes under
  `.github/` need review.
- Only this workflow should name `environment: production`; any other
  workflow on `main` that names it could sign in to Google too.
- Don't allow a tag named `main` (a tag ruleset can block it), so a tag
  can never pass for the branch.

1. Copy `deploy/cloudrun/github-deploy.yml` to `.github/workflows/deploy.yml`
   and commit it to `main`.
2. On GitHub: **Settings → Environments → New environment** `production`.
   Under **Deployment branches and tags**, pick **Selected branches and
   tags** and add the branch (not tag) `main`.
3. **Settings → Secrets and variables → Actions → Variables**: add the three
   repository variables step 5 printed: `CLOUD_RUN_SERVICE`,
   `GCP_WIF_PROVIDER` and `GCP_DEPLOY_SA`. Optional: `CLOUD_RUN_REGION`
   (default `us-central1`) and `CLOUD_RUN_MAX_INSTANCES` (default 3).

Without `CLOUD_RUN_SERVICE` the workflow does nothing. Create the environment
before setting the variables, or GitHub creates an unprotected one on the
first run. If `main`'s newest commit fails its tests, nothing is deployed
until a later commit passes.

## 6. Install the app and sign in

1. In the app's settings on GitHub, click **Install App**, choose the
   `<your org>` GitHub organization, and pick the repositories. Only repositories
   in that GitHub organization can be added.
2. Open `https://<your domain>`. It sends you to GitHub to sign in;
   approve, and you're back on Mergepace.
3. You land on your repository's page (pick another from the menu at the
   top): who is working on what, what comes next, and the last 7 days,
   read automatically.

## 7. Connect Claude

The easiest way for agents to use Mergepace: in Claude, Settings →
Connectors → **Add custom connector**, paste
`https://<your domain>/mcp`, click **Connect**, sign in with GitHub and
click **Allow**. Every Claude session can then ask Mergepace for its next
task. See [connector.md](connector.md).

## 8. Or point a command-line agent at it

Open the repository's **Agents** page on the site. Under **Command-line
agents and scripts**, click **Make an access key**. Copy it: it is
shown once, and it works on that repository only, for 90 days.

On the machine where an agent runs, install the command once. This needs Go
1.27 or newer.

```sh
go install github.com/mergepace/mergepace/cmd/mergepace@latest
```

`go install` puts it in `$(go env GOPATH)/bin`; add that folder to your `PATH`
if `mergepace` isn't found. Then:

```sh
export MERGEPACE_URL=https://<your domain>
export MERGEPACE_TOKEN=<the access key>
mergepace next --repo owner/name --agent builder-1
```

Give each agent its own name (`--agent`, or `MERGEPACE_AGENT`):
`builder-1`, `builder-2` and so on. Two agents with the same name count
as one, so they would be given the same task.

## 9. CI sign-in (for the start event launcher)

When Mergepace starts an agent in your CI with a start event launcher
([launchers/start-event.md](launchers/start-event.md)), the job can sign
in with its CI identity token instead of an access key saved as a CI
secret. GitHub Actions works today; GitLab CI comes later.

The job sends its identity token to `POST /api/v1/ci-login`:

```sh
curl -X POST https://<your domain>/api/v1/ci-login -d '{"token":"<the identity token>"}'
```

and gets a **start key** for its one start:
`{"token": "mpt_…", "start_id": "s-…", "repo": "owner/name", "role": "builder", "tier": "strong", "expires": "…"}`.
It uses that key as `MERGEPACE_TOKEN` for the rest of the run. The job's
workflow needs `permissions: id-token: write`, and asks for the token with
this server's address as the audience (`MERGEPACE_PUBLIC_URL`, exactly).

What the server needs: `MERGEPACE_TOKEN_KEY`, the database (`DATABASE_URL`),
`MERGEPACE_PUBLIC_URL` and the GitHub App. Without one of them the address
answers 503 "CI sign-in is off on this server".

Which issuers count is yours to set, not the token's: Mergepace reads keys
only from the issuers configured here, never from the address in a token.
By default that is GitHub's own issuer for github.com
(`https://token.actions.githubusercontent.com`), or
`https://<host>/_services/token` for GitHub Enterprise Server. If your
enterprise uses its own issuer, set it (several, comma separated):

```sh
gcloud run services update mergepace --region us-central1 \
  --update-env-vars MERGEPACE_GITHUB_OIDC_ISSUERS=https://token.actions.githubusercontent.com/<enterprise>
```

The issuer's keys are read with the integrations' shared client, which
refuses private addresses: for an Enterprise Server only reachable on a
private network, add its address to `outbound.allow` in the server's file
(see "On a private network" under "Good to know").

Mergepace checks each token offline, and gives a key only when all of
these hold:

- it is signed with one of the configured issuers' keys (kept for an hour;
  a key ID not seen yet makes Mergepace read the keys again, at most once a
  minute; while the issuer can't be read, the keys last read keep working
  for up to 24 hours, then sign-ins wait until it answers again);
- its audience is this server's address, and it hasn't expired;
- its repository **and the repository's owner** are the ones of the start,
  by ID, not by name;
- it belongs to the run Mergepace started: the run ID saved on the start
  record, started by the Mergepace App's own account, first attempt (a run
  someone started or ran again by hand gets no key), from the launcher's
  workflow file on the default branch;
- the start was made in the last 24 hours, by a start event launcher that
  still exists.

The key's **role and tier come from the start record**, never from the
request. Each identity token can be exchanged once, and each start gets
one key: used tokens are kept in the database until they and their start
can no longer be used, so several server copies refuse them alike. Each
repository can make 120 sign-ins an hour. The key works like a worker's
start key: one start, at most 3 hours, ending when its run is over (the worker, or the CI job, ends it).

What it answers when it refuses: 401 for a token that isn't valid
(signature, audience, expiry), 403 for a run Mergepace didn't start or
another repository, 409 for a token or start used already, 429 over the
hourly limit (with `Retry-After`) or when the launcher already has 10 runs
going on the repository (no `Retry-After`: that start gets no key, the
next start will), 503 (with `Retry-After`) when the issuer's keys or the
repository couldn't be read just now. The answers never contain the token.

What a CI start key can do: what a worker's start key can, for its one
start. Its approvals count as its launcher's: all the starts of one launcher are one
reviewer. A CI start key has no maker (nobody made a key for it), so:

- **with sign-in with GitHub on**, its approvals are refused ("Approvals
  through a CI start key don't count yet with sign-in on"): nobody's write
  access stands behind them yet. A reviewer run in CI can still review and
  comment on the pull request, but its approval doesn't count for a merge
  rule that needs a reviewer agent; have a reviewer agent with an access
  key made on the repository's **Agents** page approve, or a person;
- **without sign-in**, its approvals count, as whoever runs the server
  added the launcher.

Removing a launcher cancels the start keys CI jobs already got through it.

## After each deploy: check reviewer approval keys

`mergepace smoke` runs the reviewer approval-key flow against your server
and a test repository, the way a reviewer run does (start, `start_info`, its
approval key, `approve_pr`, `can_merge`). Run it by hand after each deploy:

```sh
MERGEPACE_URL=https://your-server MERGEPACE_TOKEN=<server-wide key> \
  mergepace smoke --repo your-org/test-repo --pr 12
```

It needs the server-wide access key (`MERGEPACE_API_TOKEN`), a test
repository with an open pull request whose rules ask for a reviewer agent
(one a person opened, not a draft, with passing checks: Mergepace only
merges agents' pull requests on its own),
and a test launcher that starts reviewers and runs as an account. It prints a
sign-in link: open it as that account and press Allow. Each step prints a
line, and the first one that fails says what to do. See
[the command line reference](guide/reference/command-line.md#smoke).

---

## Which features are on

Some features turn on only when a setting or a part of the database is there. When one is off, Mergepace says so instead of staying quiet:

- when the server starts, it writes one warning to its log for each feature that is off, with why;
- the server admin page (`/admin/workspaces`) shows "Off on this server" with the same lines.

| Feature | It needs |
|---|---|
| Agent keys | `MERGEPACE_TOKEN_KEY` |
| CI sign-in | the GitHub App, `MERGEPACE_PUBLIC_URL`, and the database (`DATABASE_URL`) |
| Approval keys for reviewer runs | the database (`DATABASE_URL`): its launcher store holds the CI sign-in records |

Alert emails (main failing for over an hour, nothing merged for two hours, stuck work recovery told about) need `MERGEPACE_SMTP_URL`, `MERGEPACE_ALERT_EMAIL` and the database: see [Email](email.md#alert-emails). Without them they are simply off.

On the hosted server (`MERGEPACE_HOSTED=1`), these three are required. While one is off, `/readyz` answers 503 with the reason, so a deploy that lost one never takes traffic. Fix the setting and deploy again.

### Companies that keep their people in sync

`MERGEPACE_COMPANY_SYNC=1` lets a workspace's owners turn on **Keep people in sync** ([Company sign-in](company-sign-in.md#keep-people-in-sync)): their company's sign-in then sends Mergepace its people and groups. It is off unless you set it, because it keeps names your server didn't have before: say so in your privacy notice first. Unset it and no company's call is answered; owners can still turn theirs off.

### A live page anyone can open

A public repository can have a page that shows its work without signing in: `/live/<owner>/<name>`. There is none until you list a repository in the server's own `.mergepace.yml`, then restart:

```yaml
live_page:
  repositories: [acme/app]
```

- **What it shows:** the changes on their way to main (title, place and state), whether tests pass on main, how many changes merged in the last 7 days, the newest three merges, how many tasks wait and for what, and the steps of the last merged change. The JSON also has `week`: the last 7 days' first and last day, changes merged, the share of time tests passed on main and how often they broke, the share merged the first time, runs wasted out of all runs, and whether some events were lost. They are the same numbers as Today and the Report show, bad ones too, and `week` is left out until enough pull requests have finished. The same facts are at `/live/<owner>/<name>.json`, which any website can read.
- **What it never shows:** account and agent names, settings, usage, costs and keys (runs wasted is the one count of usage shown). A task that isn't an issue in that repository shows as "A task".
- **Only public repositories.** Mergepace checks with the code host each time it reads the repository again. One that is private or removed answers "not found" at once, the same as one that isn't listed. When the code host can't be asked, the page stays for up to an hour after the repository was last confirmed public. With no newer read at all, it goes after a day.
- **It costs little.** A visit reads one saved answer, remade at most every 15 seconds, and never calls the code host. One address can ask 60 times a minute. The page needs the database.
- Search engines are asked not to list it.

### Counting every workspace's weak spots

With `weak_spots.everyone: true`, Mergepace counts where it gets in the way in every workspace, so you can fix it ([weak spots](server-problems.md#weak-spots)). Before you turn it on, put this on your privacy page, and tell the people who already use your server:

- what is counted: numbers for each repository and day, and the repository's rough type, never who did it, code, titles or what anyone typed;
- that it belongs to a repository in your database, kept 90 days. Don't call it anonymous: it isn't, there;
- that a problem seen in 3 or more workspaces can become a public task with no name in it, and that you can also make a public task of a problem fewer workspaces have;
- how to turn it off: an admin of the workspace, on the workspace's **Workspace** page, under **Help improve Mergepace**. That deletes what was counted at once. Turned on again, counting starts the next day (UTC), so nothing from the days it was off is counted.

### Find errors in the log

By default the server writes plain text. To let a log service tell an error from a normal line, set `MERGEPACE_LOG=json` and restart. Each line is then one JSON object with `severity` (`DEBUG`, `INFO`, `WARNING` or `ERROR`), `message`, `time` and `version`, plus the line's own fields. A crash that Mergepace caught in background work is an `ERROR` line with `stack_trace`, which many log services group by.

- To find errors, filter on `severity=ERROR`. To be told about them, set an alert on that filter in your log service.
- The "server error" and "panic in a handler" lines also have `request_id`. It is the trace ID of the request's `traceparent` header when that is valid (32 hex digits, not all zero), otherwise a new random one; anything else sent is dropped and never logged. Other lines written while a request is answered, and work a request starts in the background, don't have it yet.
- Every answer carries the same ID in the `X-Request-Id` header. When someone reports a server error (500), ask for that ID and filter on `request_id` to see everything else the request did.
- The field is called `request_id` whatever log service you use; Mergepace doesn't add names only one service knows.
- Leave `MERGEPACE_LOG` unset for plain text. Any other value stops the server at start and says to write `json`.

### The server's own model for recovery

Recovery ([When work gets stuck](guide/how-to/when-work-gets-stuck.md)) can
ask a model the server itself provides. It is off unless you set all of
these and restart:

| Variable | What it is |
|---|---|
| `MERGEPACE_RECOVERY_MODEL_KIND` | The model adapter: `openai_compatible` or `anthropic`. |
| `MERGEPACE_RECOVERY_MODEL_URL` | Its API address. Optional for `anthropic`. |
| `MERGEPACE_RECOVERY_MODEL` | The model's name, as the provider writes it. |
| `MERGEPACE_RECOVERY_MODEL_KEY` | The API key. |
| `MERGEPACE_RECOVERY_MODEL_TITLE` | What people see it called. Optional; "the hosted model" if empty. |
| `MERGEPACE_RECOVERY_MODEL_PER_MONTH` | The most checks a month each organization gets from it. Without a whole number above 0, it gets none and the rules' own words are used. |

Put the key in your secret manager and pass it in through the environment,
like the other secrets here; it is never logged or shown. A setting Mergepace
can't use is named in the log (without the key) and the model stays off.
Organizations can use fewer checks than your number, never more. Where a
plan provider is set, an organization's plan gives its number instead: see
[Plan providers](guide/how-to/plan-providers.md).

## Setting up Cloud Run by hand

Step 5's script does all of this. To do it yourself instead (it needs the
database from step 4b: the copies share their claims through it):


1. Build and push the image, then create the service with these settings:
   - **Minimum instances: 1** (not zero: background work needs a running copy).
   - **Maximum instances:** `N`, as many copies as you want at busiest
     (see [Several copies](#several-copies)).
   - **CPU always allocated** (not only during requests).
   - **Request timeout:** at least `MERGEPACE_WAIT_SECONDS` + 10 seconds. Set
     `MERGEPACE_WAIT_SECONDS` to the timeout minus 10 (for 300 s, use 290).
   - **Concurrency: 1000** (agents' waits are long requests that cost little).
   - **Memory: 512 MiB**, with the variable `GOMEMLIMIT` set to about three
     quarters of it (`384MiB`). Go then frees memory sooner as it gets close,
     instead of the copy running out. Change both together.
   - **Startup probe:** HTTP GET `/readyz`. It answers 503 until the database
     is reached and saved state is read. Liveness probe: `/healthz`.
     While it waits, the 503 line names the step and how long so far, for
     example `not ready: reading saved settings (40 s so far)`. Each start
     step that takes over 5 seconds is logged as `database: slow start step`
     with its name and time, and `database: ready after <time>; slowest:
     <step> <time>` is logged once the server is ready. Cloud Run gives the
     probe 2 minutes (24 tries, 5 seconds apart): if the slowest step is
     near that, check the database's speed and size.
   - From outside (a browser, an uptime checker), use `/ready` and `/health`
     instead: Cloud Run answers public addresses ending in "z" itself, with a
     404. The probes above run inside Google and aren't affected.
2. Put the secrets (`MERGEPACE_APP_PRIVATE_KEY`, `DATABASE_URL`, the rest of
   step 4) in Secret Manager and give the service access to them.
3. `DATABASE_URL` is any PostgreSQL address. For Cloud SQL, add the instance
   to the service and use the socket form,
   `host=/cloudsql/PROJECT:REGION:INSTANCE user=... password=... dbname=...`.
   Each copy keeps up to `MERGEPACE_DB_MAX_CONNS` connections (default 4);
   and one more, the listener. A deploy runs the old and the new version
   together for a while, so leave room for one more copy: with 3 copies and
   the default, that is (3 + 1) × 5 = 20 connections. For the first hour
   after an update from a version before 25 December 2026, each copy keeps
   one more, for the locks the older version uses. The operator's **Cases**
   page (`/admin`) shows how many connections are in use, by all copies and
   anything else connected, out of the most the database allows ("not
   known" when it doesn't say). At 80% or more for 5 minutes it opens a
   case and tells the operators like any new case. The case stays open
   while use is between 70% and 80%, its title shows the latest percentage,
   and it closes by itself once use falls under 70%.
4. Set `MERGEPACE_PUBLIC_URL` to the service's URL, and point the GitHub
   webhook at `<service URL>/webhooks/github`.
5. Set `MERGEPACE_CLIENT_IP_HEADER` to `X-Forwarded-For`, so each visitor
   is counted by their own address, not Google's (see Rate limits under
   [Good to know](#good-to-know)). Leave it out if a Google load balancer
   sits in front of the service: there the last address in that header is
   the balancer's.

Cloud Run stops a copy 10 seconds after telling it to; Mergepace finishes
its requests and saves within about 8 seconds.

If your database sleeps between uses and wakes slowly, see the last save at
shutdown under [Good to know](#good-to-know). Cloud Run always waits 10
seconds before it stops a copy, so leave `MERGEPACE_SHUTDOWN_SAVE` unset here.

Cloud Run can't go below 1 CPU here: smaller sizes need one request at a
time and CPU only during requests, and Mergepace needs neither.

---

## Pay-per-request hosting

By default Mergepace does its background work (reading CI, starting
agents, keeping numbers up to date) on timers, so it needs CPU all the
time. Most people change nothing here.

Some hosts give CPU only while a request is answered, and bill only for
that time (Cloud Run's request-based billing, and similar plans
elsewhere). There, timers stall. Set
`MERGEPACE_BACKGROUND=requests` and Mergepace instead does its due work:

- a little at the end of each request, before the answer ends, except
  the live page updates and agents' waits that stay open: it starts new
  work for about 200 ms, and a piece of work already started finishes
  first, so an answer can now and then take longer;
- on each **tick**: a `POST /internal/tick` that runs what is due for up to
  about 20 seconds.

It needs the database (`DATABASE_URL`), where the work is saved between
requests; without it the server doesn't start and says so. Any value other
than `always` or `requests` stops the start too.

### Pay only while requests run

Request-based billing costs more per second of CPU than CPU always on,
but nothing while no request runs. Agents' waits (up to 50 seconds each)
and open pages' live updates (up to 4 minutes) count as requests running.
So pick it when a copy has a request running less than about three
quarters of the time (a few people, agents now and then, quiet nights);
when agents or open pages keep it busy most of the day, keep CPU always on.

To find out before you switch, look in the server's logs (on Cloud Run:
**Logs** on the service's page, or `gcloud run services logs read mergepace`)
for the line Mergepace writes once a day:

```
time with a request in flight, last 7 days: 41% (request-based billing costs less below about 75%)
```

It is the share of the time your copies were running during which at least
one request was in flight, over the last 7 days, all copies together.
Below about 75%, request-based billing costs less; above it, CPU always on
does. It needs the database (`DATABASE_URL`), where each copy saves its
hours, so a deploy or a restart keeps the week. The first line comes a few
minutes after the first start, from what has been measured so far, so wait
a week of normal use before you decide.

On Cloud Run, the setup script does it all. Run it once with
`CLOUD_RUN_BILLING=request` in front:

```sh
CLOUD_RUN_BILLING=request bash setup.sh PROJECT_ID OWNER/REPO
```

It sets `MERGEPACE_BACKGROUND=requests` on the service, makes the tick's
secret `MERGEPACE_TICK_SECRET` in Secret Manager (or uses the one in
`mergepace.env`), and makes a Cloud Scheduler job, `mergepace-tick`, that
calls the tick on the service's own address every minute with that secret.
At the end it also prints `gh variable set CLOUD_RUN_BILLING … --body request`
with the other repository variables, so deploys keep it. Later runs read the
choice from the service, so you never type it again; when nothing changed,
the job is left as it is. Run it with `CLOUD_RUN_BILLING=instance` to go back
to CPU always on: the setting goes, and it prints the command that deletes
the job.

A merge check queued on a copy that then gets no more requests waits for the
next sweep (at most that repository's pace). A new copy goes on from the
last time each background look ran, on any copy, rather than starting its
timers again.

Anywhere else, or with another scheduler:

1. Make a secret, `openssl rand -hex 32`, and set it as
   `MERGEPACE_TICK_SECRET`, with `MERGEPACE_BACKGROUND=requests`. Without
   the secret the tick answers 404.
2. Have any scheduler send a `POST` to `<your address>/internal/tick` every
   minute, with the secret as a bearer token: cron with
   `curl -fsS -X POST -H "Authorization: Bearer …" https://mergepace.example.com/internal/tick`,
   a scheduled CI workflow, or your host's own scheduler.

The tick answers with a short summary, for example
`{"ran": 3, "failed": 0, "still_due": 0, "stopped": "done", "took_ms": 412}`,
and the server logs one `background tick` line with the same counts. A
wrong or missing token gets `401`. Work left over (`still_due`) runs at
the next tick.

Pay-per-request hosting is still being built: in this version only a
small part of the background work runs this way, and the rest moves onto
the tick in the next versions. Until then, keep **CPU always allocated**
(as set up above): the deploy workflow keeps it on whatever
`CLOUD_RUN_BILLING` says, so setting everything up now is safe.

## Several copies

With the database, running several copies at once is safe (Cloud Run's
**Maximum instances** above 1, or a deploy that starts new copies while the
old ones still run). Each copy:

- serves pages, the API and the connector (MCP), and takes webhooks;
- runs the repositories it leads. For each repository, one copy at a time
  leads it, and only that copy makes its decisions: the merge rules check
  and what follows it (merges, the merge stop, holds, updating a branch)
  and starting agents. A copy leads a repository from the first time it
  has work for it and no other copy leads it.

A webhook about a repository another copy leads is passed to that copy
through the database (GitHub sees `202 Passed to the server copy that
runs this repository.`) and acted on there, once. So is a check asked for
on another copy (from a page, an agent or the sweep).

If the copy leading a repository stops or loses the database, another copy
takes it over within a minute and first rebuilds what it decides from: it
checks again each open pull request not checked on its head lately, from
what is saved (see [What survives a restart](#what-survives-a-restart)).
Work passed to a copy is kept at most an hour.

## Backups and restoring

**Keep `MERGEPACE_TOKEN_KEY` somewhere safe, apart from the database.** Mergepace
seals saved secrets (access keys, launcher secrets) with it. A restore without
the same key brings the rows back but can't open the saved secrets, and you
would have to make them again. On a hosted server (`MERGEPACE_HOSTED=1`) each
organization's secrets are sealed with a key of its own, and those keys are
sealed with `MERGEPACE_TOKEN_KEY`: restore with the same key, or no
organization's launchers and connections can be opened or added.

Mergepace adds no backup code: your database host keeps daily backups.

| Host | Turn daily backups on | What it keeps |
|---|---|---|
| Neon | Automatic: history of the last days on the free plan | See neon.com for the current window |
| Cloud SQL | Instance › Backups › turn on **Automated backups** | Daily, kept 7 days (the default; you can keep up to 365) |

Check the window on your host's page, and that the plan stays inside your
budget. A backup you haven't restored once isn't a backup, so run the drill
below after you set this up, and again after a big change.

### Restore drill

1. Restore the host's latest backup into a **new** database (Neon: a branch
   from a past time; Cloud SQL: restore to a new instance). Leave the live one alone.
2. Point a copy of Mergepace at the new database: `DATABASE_URL='postgresql://…'`
   with the same `MERGEPACE_TOKEN_KEY` as the live one (a second Cloud Run
   service, or Mergepace on your own computer).
3. Start it. It runs the migrations as usual: the ones already applied are
   skipped, so nothing runs twice, and a dump taken part-way through a change
   just finishes it.
4. Check `/ready` answers `ready` (not `/readyz`: Cloud Run answers that
   itself), then open a repository's **Today**: its
   agents, claims and settings should be there.
5. Delete the new database. To recover for real, point the live server's
   `DATABASE_URL` at the restored one (see "Changing a setting" under
   [Good to know](#good-to-know)).
   Access keys made after the backup are refused after a restore: make new
   ones on each repository's Agents page (`mergepace login` again for a
   worker).

### Self-hosted PostgreSQL

```sh
pg_dump --format=custom --file=mergepace.dump "$DATABASE_URL"        # back up, daily (cron)
createdb mergepace_restored
pg_restore --no-owner --dbname=mergepace_restored mergepace.dump     # restore
```

Then start Mergepace with `DATABASE_URL` set to the restored database, as in
step 4b above. A test in `internal/store` runs exactly this dump and restore
and checks that no migration runs again and the rows read back.

## GitHub Enterprise Server

Mergepace works with GitHub Enterprise Server as well as github.com. Follow
the steps above on your own server's address instead of github.com, with
two more settings in step 4:

```
GITHUB_API_URL=https://<your GitHub server>/api/v3
MERGEPACE_GITHUB_URL=https://<your GitHub server>
```

- **Step 3:** create the GitHub App on your server
  (`https://<your GitHub server>/organizations/<organization>/settings/apps/new`),
  with the same fields and permissions.
- **`GITHUB_API_URL`** is where Mergepace calls GitHub, as the GitHub App
  and with `GITHUB_TOKEN`. It must start with `https://`, so tokens never
  travel unencrypted: with `http://`, Mergepace doesn't start and says so.
  A server certificate from your own certificate authority works when the
  server trusts it (the system's certificates, or `SSL_CERT_FILE`). Every link on Mergepace's pages that goes to
  GitHub (Open on GitHub, labels, rules, **Add a repository on GitHub**,
  **GitHub app settings**, and so on) uses the same server's address.
- **`MERGEPACE_GITHUB_URL`** is where people sign in with GitHub.
- **On a private network:** Mergepace reaches your GitHub server at
  `GITHUB_API_URL` directly, even on a private address; `outbound` in the
  server's file doesn't change that. CI sign-in reads its keys differently:
  see [CI sign-in](#9-ci-sign-in-for-the-start-event-launcher).

Leave both out for github.com.

## Listing hosts

Not set, Mergepace uses github.com only, as before: change nothing. To
list the code hosts a server may use, add `hosts:` to the server's file
(`.mergepace.yml`). A host that isn't listed can't be used.

```yaml
hosts:
  - kind: github
  - kind: gitlab
    url: https://gitlab.com
    app_id: 4f1c0e
    secret_env: GITLAB_OAUTH_SECRET
```

- **`kind`** is `github` or `gitlab`. `github` with no `url` is github.com.
- **`url`** starts with `https://`. List each host once: two entries can't
  share a host name (the part after `https://`, without the port), even with
  different paths or kinds. Mergepace stores each host's data under its host
  name, so nothing already saved changes.
- **`app_id`** is the ID of the host's OAuth app, for kinds that sign in
  with one (`gitlab`).
- **`secret_env`** is the *name* of the environment variable that holds the
  OAuth app's secret. Never write the secret in the file: Mergepace refuses
  to start if you do.
- **`early: true`** says that a host isn't open to everyone yet, for kinds that
  sign in with an OAuth app (`gitlab`). The Sign in page then has no button for
  it, only a line under the buttons for people who signed in with it before.
  Not set, nothing changes.

**The code host `GITHUB_API_URL` points at must be listed** (github.com when
it isn't set), as a `github` host. If it isn't, Mergepace refuses to start and
says what to add. For a GitHub Enterprise server at `ghe.example.com`:

```yaml
hosts:
  - kind: github
    url: https://ghe.example.com
```

with `GITHUB_API_URL=https://ghe.example.com/api/v3`. With no `hosts:` there is
nothing to add: the host `GITHUB_API_URL` points at is used, as before. At
start, Mergepace logs the listed hosts (kind and host name only).

Mergepace says what to fix, with the line number, when an entry has an
unknown kind, an address that isn't https, a host listed twice or a secret
in the file.

A listed `gitlab` host adds "Sign in with GitLab" to the Sign in page, once its
secret is set and Mergepace has a database. Register an application on that
GitLab server (User settings › Applications) with the scopes `read_api` and
`api`, and these two redirect URIs, one on each line, with your own address
and the host's name:

```
https://mergepace.example.com/auth/host/gitlab.com/callback
https://mergepace.example.com/auth/host/gitlab.com/connected
```

Its Application ID is `app_id`. Signing in asks for `read_api` only, and says
who somebody is. Someone who is Maintainer or Owner of a group can then connect
it at `/connect/host/gitlab.com`: they pick its repositories, and GitLab asks
them for `api`. The first group of a top-level group needs an Owner of it.
Mergepace adds a webhook to each of them, so GitLab must be able to reach
`https://mergepace.example.com/webhooks/host/gitlab.com`. Through it Mergepace
hears of each merge request: a merge into the default branch ends the tasks its
description says it finishes ("Fixes mp-7f3c1a"), whoever merged it, and one from
a fork ends nothing.

A person's approval on GitLab counts for the commit that was the newest when they
gave it; after a push, they take it back and approve again. It doesn't count
from whoever opened the merge request, pushed to it or made one of its commits,
nor from a bot or a service account. When GitLab can't match a commit's email
address to an account, nobody's approval there counts: commit with an address
confirmed on the GitLab account. With **Only another person** on, people are
matched by the GitLab account they linked under **Settings › How you sign in**,
never by name.
While someone who claimed the work has linked none, no approval given on GitLab
counts.

## Going back to an older version

The database only moves forward: a version adds its changes at its first
start, and nothing takes them out again. An older version that doesn't know
them may fail, or save data the newer one can't read.

- **By hand:** go back only to a version whose release came after the last
  one with a line **Upgrade notes**, or restore the database from before the
  update too ([Backups and restoring](#backups-and-restoring)).
- **With the deploy workflow:** it refuses to deploy a commit that lacks a
  database migration the running version has, for example after a merge that
  added one was undone. It names the files. Put them back on `main` (keep the
  file and undo only the code), and the next deploy goes through.

## Upgrade notes

### Organizations become workspaces (migration 0197)

The first start of this release moves each organization to a workspace,
and the tables `orgs` and `org_links` no longer exist afterwards. Stop every
old server copy before you start the new one: an old binary (a second copy
still running, or a rollback to the previous release) queries those tables
and fails. To roll back, restore the database from before the upgrade too.
The pages are now at `/w/<name>`, and the API at `/api/v1/workspaces`; the
old `/o/<name>` pages and `/api/v1/orgs` addresses still work through
redirects and the old API until a later release removes them.

### Organizations are made in Mergepace

The first start of this release gives each GitHub organization or account
your server knows an organization of Mergepace's own, named after its login
(so its address is `/w/<login>`; the old `/o/<login>` redirects there), and moves its projects and settings there:
every setting, lock, version and change history stays as it was, and every
secret still opens. Nothing changes on the pages yet, and you don't need to
do anything. Two accounts with the same login on different GitHub servers
each get their own organization, the second named with its server after it.
The move is part of the database migrations, takes seconds even with many
organizations, and running it again changes nothing.

### Repository settings move to settings at levels

With the database, the first start of this release moves each repository's
saved settings (on the pages: labels, agents at the same
time, claims, what agents are told, the mode, the merge rules and the rest)
to settings at levels, the home organization and project settings will use
too. Nothing changes in what is in force: the move copies only what a
repository changed from your server's settings. You don't need to do
anything.

- **While it runs.** It runs on one server copy at a time, a few
  repositories a second, and the pages keep working. A repository it hasn't
  moved yet keeps its settings but can't change them. Its settings pages say so up front ("Your settings are being moved; you can change them again in a
  minute.") and shows the settings read-only. If a save still gets through,
  it says "This repository's settings are still being moved. Try again in a
  few minutes."
  A repository it can't read from GitHub (gone, or the app can't see it) is
  given up on after 10 tries. Its saved settings stay in force as they were,
  but they are read-only: Save is refused with "Mergepace couldn't move this
  repository's settings when it updated, so they can't be changed yet." Mergepace
  tries again at each start. To fix it, check that Mergepace can still see the
  repository, then restart Mergepace.
- **Once it's done,** each server copy reads settings at levels, and saves
  go there. The old saved rows stay as they were at the move, for one
  release, so you can roll back.
- **Rolling back** to the release before this one reads those old rows
  again: the settings as they were at the move. Changes made since the move
  aren't used by the old release, and come back when you run this release
  (or a later one) again.

### Four choices an older version can't read

This release lets a repository's admins turn on four things in the app that
only its settings file could turn on before. An older version doesn't know
these saved choices, so it can't read the settings of a repository that has
one on: it holds that repository, and nothing starts or merges there.
Repositories that never turned one on, or turned it off again, aren't
affected.

**Before you go back to the release before this one,** turn these off in each
repository that uses them, under **Merging › When something goes wrong**, or
restore the database from before the update too:

- **Tests fail at random › On pull requests, when they stopped by
  themselves?** (`rerun_stopped_on_pulls`)
- **Tests fail at random › On pull requests, when an agent says they fail at
  random?** (`rerun_reported_flaky_on_pulls`)
- **Tests fail at random › Make a task for each one?** (`flaky_issues`)
- **An agent can't open its pull request › Open it for the agent?**
  (`open_pull_requests`)

If you went back already, start this release again, turn them off, and go back
once more. This lists the repositories that have one on:

```sql
SELECT repo FROM repo_settings
WHERE settings ?| array['rerun_stopped_on_pulls', 'rerun_reported_flaky_on_pulls', 'flaky_issues', 'open_pull_requests'];
```

What a repository's own `.mergepace.yml` turns on isn't saved this way and
needs nothing.

### Pages at new addresses

A repository's **Team** is now **Agents** (`/agents`), **Rules** is
**Merging** (`/merging`), and a workspace's **Rules** and **Team** are
**Defaults** (`/defaults`). The old addresses lead to the new ones. While old
and new server copies run side by side during an update, a new address can
answer "not found" from an old copy, and an old copy sends `/agents` back to
`/team`, where a new copy then shows the page. Reload once every copy is new.

## Profiling the server

When the server is slow or its CPU stays high, Go's profiles show where the
time and memory go. They are at `/debug/pprof/` and answer only the debug
key, `MERGEPACE_DEBUG_TOKEN`, sent as `Authorization: Bearer <key>`. That key
opens the profiles and nothing else. Without it the addresses answer 404, so
set it only while you profile.

On Cloud Run, keep it as a secret like the others and add it to the service
(the service account is the one step 5 made, with your project ID for
`PROJECT_ID`):

```sh
openssl rand -hex 32 | tr -d '\n' | tee debug-key |
  gcloud secrets create MERGEPACE_DEBUG_TOKEN --replication-policy automatic --data-file=-
gcloud secrets add-iam-policy-binding MERGEPACE_DEBUG_TOKEN \
  --member serviceAccount:mergepace-run@PROJECT_ID.iam.gserviceaccount.com \
  --role roles/secretmanager.secretAccessor
gcloud run services update mergepace --region us-central1 \
  --update-secrets MERGEPACE_DEBUG_TOKEN=MERGEPACE_DEBUG_TOKEN:latest
```

Take a 30-second CPU profile and open it (with your address for
`https://mergepace.example.com`; the key is read from the file, so it never
lands in your shell history):

```sh
MP_KEY=$(cat debug-key)
curl -fsS -H "Authorization: Bearer $MP_KEY" -o cpu.pprof \
  'https://mergepace.example.com/debug/pprof/profile?seconds=30'
go tool pprof -top cpu.pprof          # the busiest functions
go tool pprof -http=:8081 cpu.pprof   # or browse it, flame graph included
```

The same way:

- `/debug/pprof/heap`, `/debug/pprof/allocs`: memory in use, and all
  allocations since the start (`go tool pprof -sample_index=alloc_space`);
- `/debug/pprof/goroutine?debug=2`: every goroutine's stack, as text;
- `/debug/pprof/stats`: a short JSON of the runtime's numbers (goroutines,
  heap in use, GC count and pause, `GOMEMLIMIT`, `GOMAXPROCS`).

On Cloud Run each request may reach a different copy: a profile shows the
copy that answered it. A CPU profile can be at most as long as the server's
write time limit (3 minutes).

When you are done, turn it off again and delete the key:

```sh
gcloud run services update mergepace --region us-central1 --remove-secrets MERGEPACE_DEBUG_TOKEN
gcloud secrets delete MERGEPACE_DEBUG_TOKEN
rm debug-key
```

## What survives a restart

When the server restarts, or a second copy takes over, Mergepace reads each
thing it needs again. This table says where each decision-critical thing
lives, and what a new copy assumes until it has read it again. "Database"
means it is kept in PostgreSQL when `DATABASE_URL` is set. Without a database,
it is kept in memory only and starts empty after a restart.

"Assumes until read" is the safe side: Mergepace checks again or waits, and
never treats an unknown as "nothing waits" or "all clear".

| What it is | Decision it feeds | Where it lives | Assumes until read | Field (file) |
|---|---|---|---|---|
| Which files each agent holds (claims) | Hand-outs and claim refusals | Database; memory before the database is read | Kept as saved: a claim holds its files until it ends or expires. A claim whose pull request merged while no copy ran is released, and one whose pull request closed unmerged has its agent told to stop (the claim stays until it is given back or runs out, as after a webhook), when the first read of the open pull requests no longer shows it (a read the copy makes anyway). Claims on an issue, not a branch, aren't covered. A list that may be cut off, or saved rows older than an hour, change nothing | `Store` in `internal/lease/lease.go`; `loaded` in `cmd/mergepace/persist.go` |
| Access keys made and cancelled | Whether a key may call the API | Database | Keys are refused until they are read | `Issued` in `internal/web/server.go`; `tokensRead` in `cmd/mergepace/persist.go` |
| Each repository's settings | Routing, merge rules, starts | Database | Changes are refused until saved settings are read | `SettingsReady` in `internal/web/server.go`; `settingsSynced` in `cmd/mergepace/persist.go` |
| Recorded events (claims, pull requests, merge decisions) | Whether an agent claimed a task, so its approvals count | Database | Only events kept in memory count, so approvals through Mergepace don't count (fail closed) | `AgentClaimed`, `RepoClaimed`, `TaskClaims` in `internal/web/server.go` |
| Access keys' claims (which key claimed a task) | Whether an approval through a key counts | Database | Approvals through a key don't count | `KeyClaimed` in `internal/web/server.go` |
| Agent checks on a pull request's head | Merge decision (`merge.agent_checks`) | Database | No reports exist, so nothing merges on them (fail closed) | `AgentChecks` in `internal/web/server.go` |
| Merge holds after a dropped webhook | Whether a repository's merges wait | Database; memory per copy without it | A hold that can't be read holds | `MergeHolds` in `internal/web/server.go` |
| Tasks a person allowed (ideas setting) | Whether a held task may be handed out | Database | Nothing is allowed, so held tasks stay held | `TaskAllows` in `internal/route/route.go` |
| Prerequisites (`After:`) read as closed | Whether a task waits for another | Database; read from GitHub without it | Read from GitHub again | `Closed` in `internal/route/route.go` |
| Repository snapshot parts (issues, pull requests, tasks) | Which tasks exist and which pull requests are open | Database; read from GitHub without it | Read from GitHub again | `Saved` in `internal/route/route.go` |
| Tasks waiting for an open pull request (`add_files`) | Whether a task is skipped | Database; nothing skipped without it | Tasks are not skipped (checked again) | `PRWaits` in `internal/route/route.go` |
| Whether a repository's default branch is red | Fix-main task and whether work starts | Memory; seeded from the saved snapshot, then from main's runs | Red as saved counts as red. A main whose runs can't be read counts as red too, so the fix-main task goes out and no ordinary task does until the runs are read | `red` in `internal/route/route.go`; `seed` in `internal/route/savedsnapshot.go` |
| Issues a webhook took away recently | Hiding closed or unlabelled issues from hand-outs | Memory only | Forgotten at restart, and the task list is read from GitHub again, so a closed or unlabelled issue is not handed out: it is hidden as soon as its labels are read | `dropped` in `internal/route/route.go` |
| Each repository's main-branch runs | Main red or green | Memory; read from GitHub on the first event | Read from GitHub again on the first event | `mains` in `internal/route/route.go` |
| What each pull request's merge rules check last posted | Whether an unchanged result is posted again | Database; memory only without it | Not posted again if unchanged: the saved row counts for as long as it is kept (7 days), so a deploy posts only the checks whose result changed; a row that can't be read is posted again once | `last` in `internal/web/check.go` (`posted_checks`) |
| A commit's author and committer accounts, and a pull request's changed files at a head | Merge decision (who wrote the change, which files and submodules it touches) | Database; memory only without it | Read from GitHub again. Each is used for 10 minutes after GitHub gave it, so a renamed account or a new push is seen | `commits` in `internal/github/commitcache.go` (`commit_facts`) |
| Whether the merge rules check is required | Whether a check is needed before a merge | Memory, read from GitHub every five minutes | Read from GitHub again | `requires` in `internal/web/server.go` |
| Launcher starts and holds | Whether a start counts, and its holds | Database; memory without it | A hold counts from its first start across copies, once saved | `KeepHolds` in `internal/dispatch/run.go` |
| Wait after a launcher answered "too many requests" | Whether a launcher starts again | Memory | Waits the launcher's limit window | `retry` in `internal/dispatch/run.go` |
| Task webhook secrets and signed requests already acted on | Whether a task webhook is accepted | Database; answers 503 without it | Refused until the database is read | `TaskHooks` in `internal/web/server.go` |
| Notifications and followed pull requests | Bell and digest | Database; no bell without it | No notifications shown | `Notify` in `internal/web/server.go` |
| Merge decisions recently made | Whether a pull request merges, and which ones a reviewer or builder is started for | Memory; rebuilt by the reconciler | Rebuilt by the reconciler: at start each open pull request not checked on its head lately is checked again, spread over the first minutes; one an earlier copy checked on its head keeps that check, and is decided again when it is needed. Until then it counts as not decided, never as allowed | `merges` in `internal/web/server.go`; `startupChecks` in `internal/web/reconcile.go` |
| Pull requests the merge stop, the hourly cap or a dropped update held | How soon a held pull request is checked once merging may go on | Memory; rebuilt by the reconciler | Rebuilt by the reconciler: at start, while the saved stop or hold still holds a repository, its open pull requests are noted held again, so they are checked once it lifts. While it can't be read, they wait for their next event or the regular look | `held` in `internal/web/mergebrake.go`; `reconcileHeld` in `internal/web/reconcile.go` |
| Today's cards (what's stuck, who works, what's next, the pull requests on their way) and each repository's row on Home (its numbers and what needs people) | Nothing: what Today shows, the same for everyone (what depends on who looks is added on each visit and never saved) | Database (`page_snaps`, one row per repository and page (`today`, `home`), replaced after each read); memory only without it | A copy with no cards in memory (after a deploy, or another copy) shows the saved ones at once (Home shows each saved row the same way and asks again by itself until the new rows are in), with "Updated … ago" when they are a minute old or more, and reads again behind them once they are 5 minutes old, as with its own. So the first visit after a deploy doesn't wait for a read of GitHub. An event for a repository with saved cards (a claim, a merge, a webhook) reads them again in the background even with no page open, at most once every 10 seconds per repository, from Mergepace's saved snapshot (no GitHub calls of its own), and saves the result, so the next visit shows current cards. A repository with no saved cards is not read, and there is no timer: no event, no read. Only a read that went through is saved: one that failed or hit GitHub's limit keeps the cards saved before. Saved cards that can't be read, or that an older or newer version of Mergepace saved, are skipped and read again. Rows not saved for 30 days are deleted | `KeepPageSnaps` in `internal/web/pagesnap.go` (`page_snaps`) |
| Merge tries per commit | Whether a merge is tried again | Memory | Tried again once the retry wait has passed | `mergeTried` in `internal/web/server.go` |
| Repeat-event memories (task held, can_merge answers, next_task answers) | Only whether an event is recorded again | Memory | One extra event per restart; the timeline ignores repeats | `asked`, `heldNoted`, `askNoted` in `internal/web/server.go` |
| Wake-ups for held usage and the backstop's pace | When a held repository is started again | Memory | Read again on the next run | `wakes`, `paces` in `internal/dispatch/run.go` |

## Good to know

- **Changing a setting.** Step 5 keeps every line of `mergepace.env` as a
  secret in Secret Manager. To change one, add a new version and make a new
  revision:

  ```sh
  printf '%s' 'NEW VALUE' | gcloud secrets versions add NAME --data-file=-
  gcloud run services update mergepace --region us-central1 --update-secrets NAME=NAME:latest
  ```

  A setting that isn't secret can be set on the service directly:
  `gcloud run services update mergepace --region us-central1 --update-env-vars NAME=VALUE`.
  Each update starts a new revision, which restarts the server.
- **GitHub Enterprise settings.** `GITHUB_API_URL` is where Mergepace calls
  GitHub, and `MERGEPACE_GITHUB_URL` is where people sign in with GitHub.
  Leave both out for github.com; see
  [GitHub Enterprise Server](#github-enterprise-server).
- **Claims file without a database.** `MERGEPACE_STATE` is the file that
  keeps agent claims across restarts, the same as `mergepace serve --state`.
  It is used only when there is no `DATABASE_URL`: with a database the claims
  live there. Leave it out and claims are forgotten when the server restarts.
- **Changing the webhook secret.** Mergepace can accept the old and the new
  webhook secret at the same time, so no delivery from GitHub is refused
  while you change it:
  1. Keep the current secret as `MERGEPACE_WEBHOOK_SECRET_OLD`, set a new one
     (`openssl rand -hex 32`) as `MERGEPACE_WEBHOOK_SECRET`, and restart. On
     Cloud Run (with your project ID for `PROJECT_ID`; the service account is
     the one step 5 made):

     ```sh
     gcloud secrets versions access latest --secret MERGEPACE_WEBHOOK_SECRET |
       gcloud secrets create MERGEPACE_WEBHOOK_SECRET_OLD --replication-policy automatic --data-file=-
     gcloud secrets add-iam-policy-binding MERGEPACE_WEBHOOK_SECRET_OLD \
       --member serviceAccount:mergepace-run@PROJECT_ID.iam.gserviceaccount.com \
       --role roles/secretmanager.secretAccessor
     openssl rand -hex 32 | tr -d '\n' | tee new-webhook-secret |
       gcloud secrets versions add MERGEPACE_WEBHOOK_SECRET --data-file=-
     gcloud run services update mergepace --region us-central1 \
       --update-secrets MERGEPACE_WEBHOOK_SECRET=MERGEPACE_WEBHOOK_SECRET:latest,MERGEPACE_WEBHOOK_SECRET_OLD=MERGEPACE_WEBHOOK_SECRET_OLD:latest
     ```

  2. In the GitHub App's settings (**General → Webhook secret**), paste the
     new secret (`cat new-webhook-secret`) and save. Then delete that file
     (`rm new-webhook-secret`).
  3. Remove `MERGEPACE_WEBHOOK_SECRET_OLD` and restart. On Cloud Run:

     ```sh
     gcloud run services update mergepace --region us-central1 --remove-secrets MERGEPACE_WEBHOOK_SECRET_OLD
     gcloud secrets delete MERGEPACE_WEBHOOK_SECRET_OLD
     ```

  `MERGEPACE_WEBHOOK_SECRET_OLD` needs at least 32 characters, like the
  current secret, and only works next to `MERGEPACE_WEBHOOK_SECRET`: if
  either is wrong, the server doesn't start and says what to fix.
<a id="changing-the-token-key"></a>
- **Changing the token key (`MERGEPACE_TOKEN_KEY`).** Mergepace can use the
  old and the new key at the same time: it moves every saved secret onto the
  new key in the background, and access keys and sign-ins made with the old
  one keep working meanwhile. This is also the safe way on a hosted server
  (`MERGEPACE_HOSTED=1`):
  1. Keep the current key as `MERGEPACE_TOKEN_KEY_OLD`, set a new one
     (`openssl rand -hex 32`) as `MERGEPACE_TOKEN_KEY`, and restart. On
     Cloud Run (with your project ID for `PROJECT_ID`):

     ```sh
     gcloud secrets versions access latest --secret MERGEPACE_TOKEN_KEY |
       gcloud secrets create MERGEPACE_TOKEN_KEY_OLD --replication-policy automatic --data-file=-
     gcloud secrets add-iam-policy-binding MERGEPACE_TOKEN_KEY_OLD \
       --member serviceAccount:mergepace-run@PROJECT_ID.iam.gserviceaccount.com \
       --role roles/secretmanager.secretAccessor
     openssl rand -hex 32 | tr -d '\n' |
       gcloud secrets versions add MERGEPACE_TOKEN_KEY --data-file=-
     gcloud run services update mergepace --region us-central1 \
       --update-secrets MERGEPACE_TOKEN_KEY=MERGEPACE_TOKEN_KEY:latest,MERGEPACE_TOKEN_KEY_OLD=MERGEPACE_TOKEN_KEY_OLD:latest
     ```

     Every copy of the server needs both values: a copy still on the old
     key alone saves secrets Mergepace has to move again.
  2. Wait until Mergepace says the rotation is finished: Today › Needs you
     shows server admins **Remove the old value: rotation finished**, and the
     log has the line `Rotation finished: remove MERGEPACE_TOKEN_KEY_OLD`.
     Each copy looks within a few minutes of starting and then about every
     10 minutes, a small batch at a time, and says so once a whole look finds
     nothing left on the old key. The answer is saved in the database, so the
     item stays after a restart; it goes once the server starts without
     `MERGEPACE_TOKEN_KEY_OLD`.
  3. Remove `MERGEPACE_TOKEN_KEY_OLD` and restart. On Cloud Run:

     ```sh
     gcloud run services update mergepace --region us-central1 --remove-secrets MERGEPACE_TOKEN_KEY_OLD
     gcloud secrets delete MERGEPACE_TOKEN_KEY_OLD
     ```

     From then on, access keys made before the change stop working: make
     new ones on the repository's **Agents** page. People whose Claude
     connector wasn't used during the change sign in to it again.

  `MERGEPACE_TOKEN_KEY_OLD` must be the previous key and only works next to
  `MERGEPACE_TOKEN_KEY`: if either is wrong, the server doesn't start and
  says what to fix. Keep the old key with your backups until no backup from
  before the change is left: a restored backup from then needs it.
- **Changing the GitHub App's private key.** GitHub lets an App have two
  private keys at once, so nothing stops while you change it:
  1. In the GitHub App's settings (**General → Private keys**), click
     **Generate a private key**; a new `.pem` file downloads. The old key
     keeps working.
  2. Put the new key in `MERGEPACE_APP_PRIVATE_KEY` and restart. On Cloud
     Run (`new.pem` being the file that downloaded):

     ```sh
     gcloud secrets versions add MERGEPACE_APP_PRIVATE_KEY --data-file=new.pem
     gcloud run services update mergepace --region us-central1 --update-secrets MERGEPACE_APP_PRIVATE_KEY=MERGEPACE_APP_PRIVATE_KEY:latest
     rm new.pem
     ```

  3. Once the server works (a repository's **Today** loads), delete the
     old key in the App's settings (**Delete** next to it).
- **On a private network.** By default Mergepace calls only public
  `https://` addresses for the addresses people type in (launcher URLs,
  trackers, notifiers, CI sign-in's issuer). If some of them are on your
  private network, or your server must send its calls through a proxy, list
  them in the server's own settings file under `outbound` (`allow` and
  `proxy`; [settings file reference](guide/reference/settings-file.md#outbound)),
  then restart the server. The Setup page shows what you allowed to whoever
  runs the server, starting with "Looser:". A value Mergepace can't read
  stops the server at start, saying what to fix; leave `outbound` out to keep
  the default. It doesn't change how Mergepace reaches GitHub or
  `MERGEPACE_URL`.
- **HTTPS (Strict-Transport-Security).** Once `MERGEPACE_PUBLIC_URL` is served
  over `https://`, Mergepace tells browsers to use only https for that name for
  one year (subdomains aren't included). This header goes out on every https
  response, whatever the host (Cloud Run or your own). Moving the same
  name back to plain `http://` means browsers refuse it until that year is up,
  so keep it on https.
- **Site files and browser limits.** With no sign-in, the server answers
  `/favicon.ico` (the tab icon), `/robots.txt` (search engines may list only
  `/login` and `/docs`) and `/.well-known/security.txt` (where to report a
  problem privately; its `Expires` date is always about six months ahead).
  Every response also carries `Permissions-Policy` (camera, microphone,
  location and other browser features off) and a Content-Security-Policy that
  allows no `<base>` tag and sends forms only to the same site (the connector
  sign-in and `mergepace login` pages are the exception: their forms go back to
  the app or the CLI).
- **One address.** With `MERGEPACE_PUBLIC_URL` set, a page opened on any
  other address of the server (Cloud Run's own `run.app` address, an old
  domain) goes to the same page and query on `MERGEPACE_PUBLIC_URL`, so
  sign-ins aren't split between addresses and only one address shows the
  app. Only pages are sent there (`GET` and `HEAD`): webhooks, the API and
  agents' calls (`POST` and the rest) are still answered on any address, so
  `MERGEPACE_URL` can stay as it is. Also answered on any address: the
  health addresses (`/health`, `/healthz`, `/healthz/deep`, `/healthz/app`,
  `/ready`, `/readyz`) and addresses only reachable from inside: the machine itself
  (`localhost`, `127.0.0.1`, `::1`), private addresses such as `10.0.0.5`,
  and names without a dot (a container's name), so a proxy in front of
  Mergepace that passes its own address keeps working. Without
  `MERGEPACE_PUBLIC_URL`, every address shows the app, as before.
- **Restarts** (each deploy, each settings change) sign
  everyone out, unless you set up the database. With the database, sign-ins,
  claims and replays come back (a normal stop saves them first); without it
  they're forgotten, and agents simply ask for their next task again. With
  the database, only events from the last 2 seconds before a crash can be
  lost, and replays from the last 10 minutes. Events are written first in
  every save, also at shutdown, before settings and keys. If the database
  refuses one event, Mergepace saves the others and drops that one; if the
  waiting list ever overflows (the database away for a long time), the oldest
  go. Either way the Report says how many events were dropped since the
  server started, the server's log says "events were dropped", and the day
  is marked as maybe low. In normal running the count is 0.
- **A slow database at shutdown.** If your database sleeps between uses
  (some serverless plans do) and takes more than 2 seconds to wake, the last
  save at shutdown can run out of time, and what changed since the save
  before it (settings, access keys, replays) is lost. Give
  that save more time with `MERGEPACE_SHUTDOWN_SAVE` (for example `20s`, or
  `20` for seconds; default `2s`, at most `5m`). Set it about 8 seconds less
  than the time your host waits before it stops a copy. Cloud Run always
  waits 10 seconds: leave it unset there.
- **Several copies.** With the database, copies share sign-ins: signing out
  on one ends the session on the others within 30 seconds. If the database is
  down, signing out answers "Couldn't sign you out. Try again in a moment.",
  and signing in answers "Couldn't finish signing in: Mergepace can't reach
  its database right now. Try again in a minute." (with the web password:
  "Couldn't check the password: …"). When a repository is deleted, renamed
  or moved, or the app is taken off it, every copy forgets what it knew
  about that repository within about 5 seconds, so a new repository under
  the old name is never mixed up with the old one. If the database is down
  when GitHub tells Mergepace about such a change, Mergepace answers that
  message with 503 so it isn't lost: once the database is back, redeliver it
  from the app's **Advanced** settings on GitHub. Without the database, run
  one copy (on Cloud Run, maximum instances 1).
- **Background jobs that run on one copy at a time.** With the database,
  a second server copy (during a deploy, or one started by mistake) doesn't
  double these up. The database keeps when each is due and which copy runs
  it; any copy takes the next one that is due, and one a stopped copy left
  halfway goes to another within about 5 minutes: the Setup checks of every repository (each result is saved, so
  every copy shows the same Setup rows, and how the last check post went, the
  last status issue refusal and when a first run was seen done; **Check
  again** works on any copy),
  re-checking open agent pull requests read from GitHub, removing deleted
  projects, and the sweep of access keys whose maker lost admin. Starting
  agents and refreshing the numbers take a lock per repository, and each
  pull request's merge rules check one per pull request. Every copy does
  the rest itself: expiring claims (each one is noted once), reading the
  access keys the other copies made or cancelled (every few minutes), and
  re-checking the pull requests it posted a check on. Without the database,
  everything runs on the one copy.
- **How fresh the Report is, and what it costs GitHub.** A stored Report is
  read again when someone opens it and it is over an hour old, and, for the 3-
  and 7-day ones, after a merge (at most hourly) if someone opened it in the
  last 7 days. With nobody looking and nothing merging, Mergepace reads
  nothing for Reports. What it remembers of who looked is kept in memory, so
  after a restart a Report is read again only when someone opens it.
- **Get told when Mergepace is down, errors spike or webhooks stop.** Give a free uptime
  checker (for example UptimeRobot or Cloudflare health checks) this
  address: `https://<your domain>/healthz/deep`. Check every 5 minutes,
  alert after 2 failures in a row, and also alert when it's back up. Keep
  this one private: it can also fail when nothing is down, such as when a
  webhook is lost. For a page that shows people your uptime, see
  "A public status page" below. It
  answers `200` when all is well, and `503` with one line saying what's wrong
  and what to check:
  - `database not reached: …`: check `DATABASE_URL` and that the database
    is running;
  - `23 server errors in the last 5 minutes: see the server log`: this
    copy answered 20 or more requests with a server error (or a crash it
    recovered from) in the last 5 minutes. Each one is in the server log,
    with the kind of request (such as `GET /r/{owner}/{name}`), never its
    address, query or headers. A crash's line gives the kind of value that
    panicked, never its message. The health addresses' own `503`s aren't
    counted, so the check passes again as soon as the database is back, and
    once fewer than 20 remain in the last 5 minutes;
  - `background job not finished: "token report" (22 days). …`: a job
    that Mergepace runs by itself (a weekly report, a clean-up, a sweep)
    has not finished for 3 times its usual pace, and at least 30
    minutes. The answer names the job, never a repository. Look in the
    server log for the one Error line ("background job has stopped
    running") and the job's own lines before it, then check that the
    server has been running and the database is reachable. A job that
    ran and had nothing to do counts as finished, and a job that is
    switched off isn't watched. When more than one server copy runs, a
    job another copy runs is read from what is saved, so it isn't late
    on the others. This never fails `/healthz` or `/readyz`, so the host
    doesn't restart the server for it;
  - `no webhook for 42 minutes: …`: while the GitHub App is installed
    somewhere, no webhook arrived for 30 minutes or more, and GitHub's
    newest delivery for the App either failed or never got here. A quiet
    team sends no webhooks, so after 30 minutes Mergepace asks GitHub for
    the App's newest delivery (at most once every 10 minutes, and only
    while no webhook comes): when that one was accepted, or GitHub sent
    none, all is well. In the App's **Advanced** page, look at **Recent
    deliveries**. It also appears when GitHub couldn't be asked (for
    the installations or the deliveries): a webhook outage is never hidden.

  When `/healthz/deep` starts to fail, the server log has one warning that
  says why, and one line when it is well again (not one per request).

  With webhooks off (no `MERGEPACE_WEBHOOK_SECRET`) it doesn't look at
  webhooks. The answer never shows repository names, addresses or secrets
  (the only number it gives is the server errors'), and is reused for 15
  seconds. Each server copy answers for itself: it counts only the webhooks
  that reached it and its own errors, and it starts counting at its own
  start. Keep the host's own probes on `/healthz` and `/readyz`: they look
  at neither, so a quiet hour or a burst of errors never restarts the
  server.
  **During a planned switch** (such as moving to another host), pause the
  check in the uptime checker before you start and resume it once webhooks
  show `200` again, so nobody gets an alert for it.
- **A public status page.** Let it watch `https://<your domain>/healthz/app`,
  every 5 minutes. It answers `200` while the server runs and its database
  answers, and `503` with `database not reached: …` when it doesn't: that is
  when the app is down for the people who use it. Quiet webhooks, a late job
  and server errors don't change it: they are for you, on `/healthz/deep`.
  Without a database it answers `200`, as `/ready` does. It needs no sign-in,
  names no repository and reuses its answer for 15 seconds. The hosted app's
  status page is
  [stats.uptimerobot.com/95tuE4hD4r](https://stats.uptimerobot.com/95tuE4hD4r)
  (not a place to report problems).
- **Get a GitHub issue for each server error (`MERGEPACE_PROBLEMS_REPO`).** Set it
  to a repository, as `owner/name`, and a crash or an error that keeps happening
  opens one issue there, without repository or personal names. See
  [Issues for the server's own errors](server-problems.md).
- **Logs:** Cloud Run › the service › **Logs**, or
  `gcloud run services logs read mergepace --region us-central1`. They never
  contain tokens or codes.
- **Who sees server settings (`MERGEPACE_SERVER_ADMINS`).** Names like
  `MERGEPACE_TOKEN_KEY` and `DATABASE_URL`, and links to the GitHub App's
  own settings, show only to whoever runs the server: by default the
  person who owns the GitHub App (nothing to set). If a GitHub organization owns
  it, or others run the server too, set their GitHub logins, comma-separated:
  `MERGEPACE_SERVER_ADMINS=octo,hubot` (see "Changing a setting"). Everyone else reads
  "Ask whoever runs this server to …". On the hosted server only the
  listed logins see them. Without sign-in with GitHub, everyone sees them. The list matches logins, so if a listed login is
  renamed, update the list: whoever takes the old name would see these
  settings (only the text; it gives them no access).
- **`MERGEPACE_HOSTED=1`** is for the public hosted
  Mergepace: it hides server settings from everyone except the logins in
  `MERGEPACE_SERVER_ADMINS` (the GitHub App's owner doesn't count there, and
  without the list nobody sees them). It also seals each organization's
  secrets (launcher secrets and connections) with a key of the
  organization's own, one key for all the GitHub organizations and
  accounts linked to it, so deleting an organization destroys its
  secrets on their own: its key goes first, so none of them opens from
  then on. A GitHub organization or account unlinked from it gets a key
  of its own. Secrets saved before are moved onto the right key about
  once an hour. Those keys are sealed with `MERGEPACE_TOKEN_KEY`, so keep it
  unchanged on a hosted server (see "An access key leaked" below). Leave it
  unset on your own server; secrets already sealed with an organization's
  key still open there. `true`, `yes` and `1` turn it on, `false`
  and `0` (or leaving it out) turn it off; any other value stops the
  server with a message saying what to set.
- **Cases (`/admin`).** Whoever runs the server opens `/admin` from the
  **Cases** link at the top of every page, which shows how many cases are
  open. It lists the open cases, the oldest first, one sentence each; press
  one to open it in a side panel with what Mergepace knows, and
  **Close the case** asks why (Fixed, Not a problem, They'll handle it) and
  writes a line in the log (`/admin/log`, newest first). A repository is
  never named there: it reads "Repository 2", numbered by when the
  workspace added it. Anyone else gets "not found". A case about a
  workspace links to that workspace's page (below).
  A report someone sent with **Report a problem** says **Needs you** while
  it waits for an answer and **Waiting for them** once you answered; the
  ones that need you come first. Its case shows their words as plain text
  (a link or a picture in them never works), the page they sent it from
  and the names they agreed to send, and the messages. Write an answer
  and press **Send answer**: they get one notification in the app that
  opens their report, and see the answer as from "Mergepace's team",
  never with your login. When they chose emails under **Email me** and
  confirmed an address, the answer also goes there once, as plain text
  with a link to their report (needs email set up, see [Email](email.md));
  if that email doesn't go, the case says so and the answer is still in
  the app. The log gets a line without the answer's words.
  Only someone signed in on the page can send: no access key, the API or
  an agent can. Pressing twice sends once, and if they wrote again while
  you were writing, nothing is sent and your answer stays in the box.
- **One workspace (`/admin/workspace/{name}`).** The name is the owner's,
  in lower case. Open it from the list of workspaces or from one of its
  cases. Its head says in one sentence that it is running, or what is stuck
  and for how long. Below: **Stuck work** (where, what waits and for how
  long, from its open cases), **Plan and limits** (its use of each limit
  against what this server allows), **Cases before**, **What we did here**
  (the log lines about it) and **Remove**. It shows saved data only and
  never asks GitHub. A repository reads "Repository 2", with the same
  number as in its cases; no repository name, task title, pull request
  title or report text is on it. A part that can't be read says so and the
  others still show. Anyone who doesn't run the server, and anyone asking
  for a workspace that doesn't exist, gets "not found".
- **People (`/admin/people`, `/admin/person/{id}`).** **People**, under
  **Look up**, lists the accounts, newest first, 25 at a time (**Older accounts** goes
  to the next page), with a search by name or login. A person's page says
  how they sign in, when they joined and were last here (from the saved
  sign-ins), and where they stopped and for how long: someone who signed in
  and did nothing else reads "no workspace yet". Below: the workspaces where
  Mergepace gave them a role, with the access keys they made and agents they
  added in each, and how far each workspace got (repository, agent, first
  task, first merge). A workspace's page has a **People** section with the
  roles given in Mergepace, each linking to the person. Roles that come from
  GitHub aren't saved, so they aren't listed. No email address, key, secret,
  repository name or title is on either page; a name that looks like an
  address reads "Account 12". Anyone who doesn't run the server, and anyone
  asking for an account that doesn't exist, gets "not found".
- **Sign out everywhere and Delete account (a person's page).** Under
  **Their account**, **Sign out everywhere** ends every browser and agent
  app the person is signed in with; their account, roles, keys and history
  stay, and they can sign in again. **Delete account** deletes it the same
  way the person's own **Delete my account** does: their connections and
  secrets first, then the keys they made, their sign-ins, notifications and
  roles, and their login in history reads "a deleted account". When they
  are the only Owner Mergepace gave in a workspace, the confirmation says so
  first. Each asks first and needs a reason picked from a list, and writes a
  line in the log that names the account by its number, never by name or
  login. Delete account needs a sign-in here from the last 15 minutes:
  otherwise the press signs you in again and comes back to the page, with
  nothing done. Neither is offered for the account you're signed in with:
  change that one in your own **Settings** (**How you sign in**, **Delete your
account**). Only a person signed in on the
  page can press either: never an access key, the API or an agent.
- **Turn an agent off or on (`/admin/server`).** **This server**, under
  **Look up**, lists the agents **Add an agent** names, each **On** or
  **Off** for every workspace. Use it when a service closes or breaks: no
  code change and no restart. Press **Turn off** beside the agent, pick why,
  and press it again. Within two minutes:
  - the agent isn't offered under **Add an agent** any more, and adding it
    through the API or for your CI is refused with the reason;
  - Mergepace starts nothing on its connections, and a worker that runs it
    gets no work. Each one's line on the **Agents** page says so. Work that
    already started finishes, and other agents take the free tasks.

  Nothing is removed. Press **Turn on** and the connections and workers
  start again by themselves. Where Mergepace can't tell which agent runs,
  it goes on while the agent is off: one that signs in to Mergepace by
  itself (Codex, Grok Build (formerly Cursor) or Antigravity where a person works with it, or
  Copilot once a task is assigned to it), a CI workflow or webhook set up
  before, and a worker run with `--once`, with `--poll` or with a
  `mergepace` program from before December 31, 2026. "Another agent" has no
  switch. Each press writes a line in the log. Only a person signed in on
  the page can press. The switches are in the database, so every server copy
  follows them. If they can't be read when a server starts, it starts no
  agent that has a switch until they can.
- **Safe fixes (Unstick and Suggest it).** Each stuck thing on a
  workspace's page, and on its case, shows its safe fix, or "None, a person
  there decides". Where the repository chose "Fix what's safe" the button
  names the fix, such as **Hand out again**, and Mergepace does it the next
  time it looks at that repository, after checking again that it still
  applies. Elsewhere it reads **Suggest it**, and the fix goes to the
  workspace's admins to apply with one press. A press asks first, needs a
  reason, and writes a line in the log; the workspace sees what was done
  and the reason. The row then says how it goes (asked, done, or refused
  and why) and updates by itself. Only a person signed in on the page can
  press: never an access key, the API or an agent, and not on a server
  without sign-in.
- **Organizations on this server (`/admin/workspaces`).** Whoever runs the server (the
  same people who see server settings, above) can open `/admin/workspaces` (the
  **Workspaces** row of Cases; the link to Cases is on the guide and the
  privacy and terms pages included, when the server has a database): one list of
  the organizations using this server, 100 a page, with their repositories
  (0 when all of them stopped using Mergepace but their data is still
  kept, so you can still remove it),
  agents with a claim now (agents holding files for a task; a run Mergepace
  started counts once it claims one), when each was added and any limit it is near (see
  **Limits per organization** below), and how many new
  organizations started today against the daily cap. Each name links to
  the workspace's page, and **Search by name** finds the ones whose name
  holds the words you type. **Remove** is on the workspace's page: it asks first,
  needs a reason picked from a list and a sign-in here from the last 15
  minutes (otherwise it signs you in again and comes back to the
  workspace's page, with nothing deleted), writes a line in the log, and
  only a person signed in on the page can press it (on a server without
  sign-in, its admins delete its data from a repository's **Stop using**
  page instead). It
  lists what goes (on a server not connected to GitHub, it also says the
  organization's projects and its repositories' settings stay, since the
  server can't tell which are the organization's, unless an earlier
  deletion of the organization saved its GitHub server: then they go
  too), then deletes the organization's data in small batches,
  secrets first; its row in the list says **Removing…** until it is done (with how
  far it got, such as "3 of 9", once Mergepace has counted what goes).
  When the removal started without knowing the organization's GitHub
  server, everything else is deleted but its projects and its
  repositories' settings stay, and the page says so. If this server is
  connected to GitHub, that note links to the workspace's page, which
  offers **Remove** again: press it to remove them too. If it isn't, they stay until it is; then press **Remove**
  again. Reload the
  page to see how far it got (a removal that
  stopped partway, for example when the server restarted, goes on when you
  do). An organization whose app was uninstalled keeps **Remove** while
  its data waits to be deleted: Mergepace first checks with GitHub that
  the app is still gone (installing it again calls the deletion off), and
  its row says **Removing…** once deleting has started; until then the
  page says when its data goes and that installing the app again keeps
  everything. Its projects go too when Mergepace knows the organization's
  account: the one recorded when its repositories were taken on, or the one
  recorded when the app was uninstalled or its owner deleted the
  organization. They stay when no account is recorded (organizations taken
  on before this change, with no uninstall before) or when its repositories
  recorded different accounts; the confirmation lists the projects only when
  they go. Nothing
  changes on GitHub: the app stays installed, so remove it there too if the
  organization shouldn't come back. Everyone else gets "not found" there.
- **Rate limits.** The API (`/api/v1/*`) and the connector (`/mcp`) allow
  120 calls a minute per access key (the server-wide one included) or per
  signed-in person, and 20 failed sign-ins (missing or wrong key) a minute per
  address. Over a limit, the API answers `429` with `Retry-After`
  ("Too many calls from this key. Wait a minute, then try again."), and the
  connector answers tool calls with a tool error saying the same; nothing is
  read from GitHub for a refused call. An address with too many failed
  sign-ins is refused until its minute is over, even with a right key.
  Webhook deliveries with a bad signature are limited to 20 a minute per
  address too; an address over it is refused with `429` for the rest of
  its minute, even for deliveries signed with the right secret.
  Addresses are counted as for the web password. Behind a proxy, every
  caller seems to come from the proxy's address, so one sender's bad tries
  would hold everyone, GitHub's own webhooks included: set
  `MERGEPACE_CLIENT_IP_HEADER` to the header the proxy fills with the
  visitor's address. `deploy/cloudrun/setup.sh` already sets it
  (`X-Forwarded-For` on Cloud Run); set it yourself behind any other proxy.
  If requests arrive with `X-Forwarded-For`, `Forwarded` or `Fly-Client-IP`
  and the setting is empty, the server admin's Setup page names the header
  to set.
  Each organization also has its own cap of calls a minute across all its
  keys and people (`calls_per_minute` below). Builds from `/download` are
  limited to 30 an hour per address (`SHA256SUMS` isn't counted); over it, the
  server answers `429` with `Retry-After` ("Too many downloads from this
  address. Wait a few minutes, then try again."), and the install line stops
  with "couldn't download". The limits are constants in
  `internal/web/ratelimit.go`. A build is sent as a stream, not in one
  piece, so a host that caps one answer at 32 MiB (Cloud Run) doesn't break it.
- **Privacy and terms pages (`privacy_file:`, `terms_file:`).** To show your
  own privacy and terms text, put each in a file and give the paths in the
  server's own `.mergepace.yml` (never a repository's):

  ```yaml
  privacy_file: /etc/mergepace/privacy.md
  terms_file: /etc/mergepace/terms.md
  ```

  The files are Markdown (plain text works too), up to 256 KB, and are read
  once when the server starts, so restart it after you change one. When set,
  `/privacy` and `/terms` show the text to anyone, without signing in, and
  the sign-in page and every page's footer link to them; the privacy page
  also links to [What Mergepace keeps](guide/what-mergepace-keeps.md). Leave
  a path out and that page answers 404 with no link: most servers set
  neither. A file that is missing, empty, too big or can't be read stops the
  server at start, saying which one.
- **Limits per organization (`org_limits:`).** On a server many
  organizations share, each organization can add at most (repositories
  count over every GitHub organization and account linked to it; the
  other caps count each GitHub organization or account on its own, and
  `orgs:` names them by that login):

  | Cap | Default | What counts |
  |---|---|---|
  | `repositories` | 500 | repositories with Mergepace on, over all the GitHub organizations and accounts linked to the organization: each one is counted the first time Mergepace serves it (its page, an agent's call, or an event from GitHub); removing the app from it frees its place, and so does **Stop using Mergepace** until someone uses Mergepace there again |
  | `keys` | 300 | worker and agent access keys not cancelled |
  | `launchers` | 50 | launchers in all its repositories (the worker launchers Mergepace makes for a waiting worker don't count) |
  | `waiting_slots` | 1,000 | worker slots waiting at once across its repositories (each repository's own 100 stays) |
  | `calls_per_minute` | 1,500 | API and connector calls a minute across its keys and people (each key's and person's own 120 stays) |

  Two more values are for the whole server, not for each organization:

  | Cap | Default | What counts |
  |---|---|---|
  | `new_orgs_per_day` | 10 on the hosted server (`MERGEPACE_HOSTED`), no cap otherwise | organizations that start using the server in one UTC day. A new organization is one with no repository recorded yet (one whose places were all freed still counts as known). Once the day's places are taken, a new organization is refused with "No more new workspaces today. Try again tomorrow." (and where to write when it can't wait, if `MERGEPACE_SUPPORT_URL` is set) and gets nothing: its GitHub events are not handled and no agent is started for it. Organizations already in are never refused by it. The server's operators who have signed in get one notification a day once the places are taken. The day starts at 00:00 UTC. Not allowed under `orgs:`; change it in the server's `.mergepace.yml` and restart the server |
  | `orgs_per_account` | 5 on the hosted server (`MERGEPACE_HOSTED`), no cap otherwise | organizations one person may make. Their next one is refused with "You have made 5 organizations, the most this server allows each person. Delete one you no longer use, or ask whoever runs this server for more."; deleting one makes room. The organizations Mergepace made itself for each GitHub organization or account don't count. Not allowed under `orgs:` |

  Most servers never need to change them. To change them, set them in the
  server's own `.mergepace.yml` (never a repository's), for every
  organization, for some, or both:

  ```yaml
  org_limits:
    keys: 300
    launchers: 50
    orgs:
      fabrikam: {repositories: 2000}
  ```

  Each value is a whole number from 1 to 1,000,000. A misspelt name, a 0
  or a value outside that range stops the server at start, saying what to
  fix. A value you leave out takes its default. A cap only refuses adding
  more: if you lower one, what an organization already has keeps working.
  Repositories, keys and launchers are counted in the database when one is
  added, so every server copy counts the same ones; without a database
  (one copy, memory only) they aren't capped. The repositories a server
  already used when it was upgraded (saved settings, an access key, a
  launcher, or an agent pull request in the last 90 days) count as added,
  so none of them is refused. A renamed repository keeps its place; one
  moved to another organization counts there. While the database can't be
  read, a repository not counted yet (so, a new organization too) is
  refused with "try again in a minute"; ones already counted keep working, and events from GitHub for
  them are still handled. Waiting worker slots are counted in the
  database across every copy too (in memory with one copy and no
  database). Once a copy holds its 10,000 waiting slots, waits are shared
  fairly per organization, per copy. With the default cap of 1,000 per
  organization this matters mostly when `org_limits` raises
  `waiting_slots` for one organization. Calls a minute are counted in memory by each server copy on
  its own: with several copies, each one allows the full
  `calls_per_minute`, so an organization can send up to copies × the cap.
  Sign-ins, health checks and GitHub's signed webhooks aren't counted.
  Neither is pausing (the API's pause and the connector's
  `pause_everything`), so the safety stop gets through when an
  organization is over its cap; it still needs write access and counts
  against the key's or person's own 120. A call that isn't for one
  organization's repository (the server-wide
  access key, or a connector call naming none) counts only against its
  own 120. What people see when a cap refuses:
  [Limits per organization](guide/troubleshooting.md#org-limits).

  You see it coming. Once an organization uses 80% of its repositories,
  keys, launchers or waiting worker slots, **Home** shows a
  line for it, for example "fabrikam uses 410 of 500 repositories this server
  allows." The line appears under the organization's name, or at the top
  when there's only one. Above a lowered cap the line says so: "fabrikam has
  620 repositories; this server allows 500, so no more can be added." If
  you run the server, every repository's **Setup** page also lists, in
  **Organizations near this server's limits**, the organizations at 80% or
  more of any cap, the worst first and at most 20. Nobody else sees that
  list. Calls a minute aren't in these lines: they change every minute and
  are counted by each server copy on its own. Both need the database.
- **Docs links (`MERGEPACE_DOCS_URL`).** Some pages link to docs outside
  the in-app guide, for example the CI page from a Setup check. Without
  `MERGEPACE_DOCS_URL` those links are shown as plain text, and the footer's
  build link is left out. If you run a fork or a copy of the docs, set
  `MERGEPACE_DOCS_URL` to the folder that holds the pages, with no trailing
  page name, and the links go there instead. Example:
  `MERGEPACE_DOCS_URL=https://docs.example.com/mergepace`
  (the CI page is then `https://docs.example.com/mergepace/ci.md`).
- **Report a problem (`MERGEPACE_SUPPORT_URL`).** Set it to a support page
  (`https://…`) or an email address (`mailto:help@example.com`) and every page
  shows **Report a problem** next to **Help**. An `https://` address is opened
  as it is. A `mailto:` address opens a short **Report a problem** page that
  shows the address with a **Copy** button and an **Open in your email app**
  link (for people whose computer has no mail app set up). That link's email
  has the subject "Mergepace: problem on <page path>" and a body that holds the
  server's version and the page path only: no query string, repository
  settings, names or tokens.
  Without it the link isn't shown. Anything else stops the server at start
  with "MERGEPACE_SUPPORT_URL must start with https:// or mailto:", a bare
  email address too: only `setup.sh` adds `mailto:` for you, so anywhere
  else write `MERGEPACE_SUPPORT_URL=mailto:help@example.com`.
- **Reports as cases (`MERGEPACE_REPORTS=on`).** With it and a database,
  **Report a problem** opens a short form at `/support` for anyone signed
  in, wherever `MERGEPACE_SUPPORT_URL` points: what happened, and what they
  expected. Sending it opens a case on your **Cases** list (`/admin`) and
  tells you as other cases do; the person sees their reports below the
  form, each saying whose turn it is, and `/support/{id}` shows one with
  its answers. Mergepace adds the kind of page they were on (its route,
  such as `/r/{owner}/{name}/pr/{n}`, never its address), the version and
  the time. The names on that page (the repository, and the pull request
  or task) go only when they tick the box that lists them, and only for a
  repository they can open on GitHub when they send. Someone signed out
  still sees the email address, or a **Sign in** button when there is
  none. Without the setting, or without a database, everything stays as
  above. **Before you turn it on for a server other people use, say on
  its privacy page (`privacy_file`) what is kept** (their words, the page,
  the names they chose to send, the answers, for 180 days after the case
  closes) **and who reads it** (whoever runs the server).
- **Webhooks and how fresh the lists are.** Mergepace reads a repository's
  open pull requests at most once a minute and reuses that list for the
  pages, agents and the part that decides whom to start. A GitHub webhook
  makes it read again at once. Without webhooks (or if they stop arriving),
  that list can be up to a minute old, so a reviewer may start one run
  later than it could have. Nothing is lost; it only waits.
- **The worker container (`MERGEPACE_WORKER_IMAGE`).** Build the worker
  image from your server and push it to a registry
  ([worker-container.md](worker-container.md#build-the-image-for-whoever-runs-the-server)),
  then set `MERGEPACE_WORKER_IMAGE=ghcr.io/acme/mergepace-worker:latest`
  on the server (see "Changing a setting").
  **Add agents** then gives a `docker run` line for it first. Without it,
  the container choice is hidden. A value that isn't an image name stops
  the server at start with what to fix. Rebuild the image when you update
  the server.
- **Who sees what:** see [github-app.md](github-app.md).
- **An access key leaked, or someone who made access keys left?** On the repository's **Agents** page, under **Access keys**, press
  **Cancel**, then **Cancel the key**; the other keys keep working. To stop
  every access key at once, change the token key ("Changing the token key"
  above) and remove `MERGEPACE_TOKEN_KEY_OLD` as soon as Mergepace says the
  rotation is finished: the old access keys work until then. Then make new
  ones on the repository's **Agents** page. Don't change `MERGEPACE_TOKEN_KEY`
  without keeping the old one as `MERGEPACE_TOKEN_KEY_OLD`: saved secrets
  (launchers, connections, sign-ins) can't be opened any more, and on a
  hosted server (`MERGEPACE_HOSTED=1`) no organization can add launchers or
  connections. If you did, put the previous key back.
- **The server-wide access key (`MERGEPACE_API_TOKEN`)** is for a server on
  your own computer or for one repository only. It works on every
  repository the server reads, so with the GitHub App Mergepace won't start
  while it's set: unset it and give each agent its own access key (made on
  the repository's **Agents** page). If you run the server for yourself only
  and mean to share it, also set `MERGEPACE_ALLOW_SHARED_TOKEN=1`; even
  then it can't approve pull requests, and listing claims through it needs
  `?repo=owner/name`.
- **CI step:** the `@v0.1.0` pin in [ci.md](ci.md) is a
  [release](releases.md) of this repository. A private copy needs its own tag,
  and `GOPRIVATE` and a token in CI.
- **Turning it off:** `gcloud run services delete mergepace --region us-central1`
  stops the service's billing; delete the Cloud SQL instance
  (`gcloud sql instances delete mergepace-db`) for the database's, or the
  whole project to remove everything.

## Finding the slow pages

Every page should show something within 1 to 2 seconds. When an answer takes
1 second or more, the server writes one line to its log, at warning level,
with the message `slow page`. On Cloud Run, find them in Logs Explorer with:

```
textPayload:"slow page" OR jsonPayload.msg="slow page"
```

Each line has `route` (the page's pattern, for example `GET /r/{owner}/{name}`:
never the real address, so no repository, person or query is in it), `ms`,
`bytes` and `status`. A route writes at most one line a minute: `slow_answers`
says how many slow answers the line stands for, and `slowest_ms` the slowest
of them. It also says what the answer waited for: `code_host_calls` and
`code_host_ms` (the git host), `db_queries` and `db_ms` (the database), and
`slowest_call` with `slowest_call_ms` (the slowest git host call, by its
endpoint pattern, never a repository or person). Calls that ran side by side
count once, so a wait is never longer than `ms`. The live updates, the connector (`/mcp`) and the worker's wait are
left out, because they stay open on purpose.

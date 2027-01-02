# Merge rules

Merge rules decide who may merge a pull request: the agent on its own, after
a reviewer agent approves, after people approve, or nobody. Each repository's
admins choose them on its **Merging** page (`/r/owner/name/merging`): one of
four answers to **How careful**, or rule lines of your own. Each setting is a
row that shows what is in force; press it to open its panel. A rare value is
under **Changed less often** in the panel it belongs to.

- **Your choices**: **How careful**, **Who merges**, **Risky files**,
  **Folders with their own rule**, **Folders that need no tests** (only where
  the server allows it), **Whose approval counts**, **Speed** and **Enforced
  on GitHub**.
- **When something goes wrong**: **A merge breaks main**, **Tests fail at
  random**, **A change falls behind or conflicts**, **An agent can't open its
  pull request** and **Work gets stuck**.
- **For engineers**: which changes come from agents, branch names, the test
  statuses you trust and the settings file.

A panel saves only what you changed in it, and offers **Undo**. A change that
lets more merge is listed first, starting "Looser:", and nothing is saved until you confirm. How many agents work at once, and when, is set on the
**Agents** page, under **How much**.

The repository's [mode](modes.md) comes first: in **Watch only** nothing
merges through Mergepace and its check is neutral; in **Hand out work**
people merge, so `can_merge` never says yes; only in **Full** (the default)
do the rules below let agents and Mergepace merge.

## The easy way: one answer

**How careful** on **Merging** offers **Only people approve**, **Careful**,
**Balanced** and **Fast**. A pick keeps who reads risky files; when only you
can approve pull requests here it gives them to a reviewer agent, says so, and
lists that as looser too.

The panel of **How careful** asks one question, and the answer in force is
picked. An answer that only gets stricter saves at once, with **Undo** (see
[Undo the last save](#undo-the-last-save)). An answer that makes merging looser
in any way (a rule line, the reviewer settings or "Merges an hour") saves
nothing yet: the panel first lists **every** line that gets looser, under
**Looser:** (never only the strictest), and saves when you confirm. When Mergepace
can't tell whether something gets looser, it asks too. The `preset:` name in
the table is what `.mergepace.yml` uses for the same answer. Only the
repository's admins can change it: others are told that only the admins can.

**Only people approve** where nobody else can approve would stop every merge,
since the code host lets nobody approve their own pull request. So before it
saves, Mergepace says "Nobody else here can approve, so nothing will merge."
and offers **Add someone**, which opens who has access on the code host, and
**Save anyway**. A new repository's first screens ask the same. A workspace's
default names its repositories that would stop. The API saves as you ask and
says it in `message`. When Mergepace can't read who has access, it says so and
saves.

Every answer starts with the same lines: while tests are failing, still
running or none have run, nobody merges (this comes first, so it holds for
risky files too); changes to risky files, and pull requests with a security
alert open (or alerts that can't be read), need what the answer says. The
three answers that let agents merge something then add **Outside its task's
Paths**: a pull request that changes files its task's `Paths:` line doesn't
cover never merges on its own. It needs a reviewer agent, or what "Everything
else" asks if that is stricter (see [Outside its task's Paths](#outside-its-tasks-paths)).

| Answer on the page | `preset:` name | Agents merge on their own | Everything else | Risky files and open alerts |
| --- | --- | --- | --- | --- |
| **Only people approve** | `people_approve` | Nothing | 1 person approves | 1 person approves |
| **Careful** (Recommended) | `only_docs` | Changes only to documents and pictures under `docs/**` and to `**/*.md`, 300 lines or fewer (code under `docs/` counts as risky) | A reviewer agent approves | 1 person approves |
| **Balanced** | `small_changes` | 300 lines and 15 files or fewer | A reviewer agent approves | 1 person approves |
| **Fast** | `tests_pass` | Everything else | (nothing left) | 1 person approves |

**Which file and rules the server loaded.** To see, without the server's logs,
which settings file was read and the merge rules a repository uses right now,
open **Merging › For engineers**. It shows the settings file's path, when the
server read it (or that no settings file was read and the built-in defaults
are used), and the rules in use, with where they come from.

**What is in force now.** The **Merging** page's rows say what is in force, and
**Folders with their own rule** opens the rule lines, with **Change the rules**
to edit them on their own page (`/r/owner/name/merging/rules`). Rules are named
in plain words, like "Changes to deploy/, internal/access/ and 4 more". The
first rule that fits a change decides, and nothing merges while tests fail or
haven't run.

While you edit a line there to ask for 2 or more reviewer agents and only
Mergepace's own starts can approve, a hint under the count says "Your agents
can give 1 review that counts here. With 2, these pull requests wait for a
person.", with **Fix it**. You can still save: the hint only tells you.
**Setup** shows the same as a step to fix (see "Reviewer agents" below).

Rules that match none of the four answers (for example, rule lines you
changed yourself) show in **How careful** as **Your own**, and count as the
strictest: picking an answer then asks first and lists what it removes.

**The default.** A repository that never chose rules, on a server whose
`.mergepace.yml` has no `merge` section, gets **Careful**: tests not
passing, nobody merges; risky files, 1 person; security alert
open, 1 person; changes files outside its task's Paths, a reviewer agent;
only docs, at most 300 lines, the agent merges; anything else, a reviewer
agent. "Only docs" means documents and pictures under
`docs/` and Markdown files anywhere: code under `docs/` (what a docs build
runs, scripts and pages a site serves, hidden files) is on the risky-files
list, and that line comes first.

**When nobody else can approve.** While nothing is saved (no rules for the
repository, its project or its organization, and no `merge` section in the
server's `.mergepace.yml`), risky files and open security alerts need **a
reviewer agent** instead of 1 person as long as nobody besides whoever opened
the pull request can approve pull requests in the repository, for example
when your agents open them under your own account. Once someone else can,
they need 1 person again. Mergepace reads who can approve each time it
decides (the count is kept up to 15 minutes), and while it can't read it,
they need 1 person. The answer says which applied, for example "Risky files
and open security alerts need a reviewer agent here, because nobody else can
approve pull requests." Rules you saved or wrote are never changed this way.

The default used to be the older `low_risk` set. Compared with it, the new
default is looser in two places and stricter in two:

- Looser: risky files need 1 person instead of 2, and changes over 300 lines
  or 15 files need a reviewer agent instead of 1 person.
- Stricter: failing or unfinished tests now block risky files and open
  alerts too, and small changes to tests alone need a reviewer agent (the
  agent used to merge them).

To keep the old default, set `preset: low_risk` in the `merge` section of
`.mergepace.yml`: you get its rules with the tests line first and today's
risky-files list (see below), which is only stricter than before.

**Older names still work, and only got stricter.** A `.mergepace.yml` with
`preset: people_only`, `low_risk` or `agents_green` keeps working. Each now
puts "Tests not passing: nobody merges it" first (failing tests block every
merge) and uses today's longer risky-files list:

- `people_only`: tests not passing, nobody merges; anything else, 1 person.
- `low_risk`: tests not passing, nobody merges; risky files, 2 people;
  security alerts open, 1 person; small docs or tests changes (300 lines or
  fewer, only `docs/**`, `**/*.md`, `**/*_test.*`, `**/test/**`,
  `**/tests/**`), the agent merges; other small changes (300 lines, 15
  files), a reviewer agent; anything else, 1 person.
- `agents_green`: the same lines as `tests_pass`, without "Outside its
  task's Paths".

**How careful** offers only the four answers. Rules saved from an
older preset show as **Your own** there; pick an answer to replace them
(it asks first and lists what it removes).

**Risky files** (the default list) are 122 patterns, grouped here as the
rule groups them:

- data and access: `migrations/**`, `auth/**`, `payments/**`, `billing/**`,
  `security/**`, `*.sql`, `secrets/**`, `infra/**`, `terraform/**`;
- dependencies and lockfiles, for every common language: `go.mod`, `go.sum`,
  `package.json`, `package-lock.json`, `yarn.lock`, `pnpm-lock.yaml`,
  `bun.lock*`, `Cargo.toml`, `Cargo.lock`, `pyproject.toml`,
  `requirements*.txt`, `poetry.lock`, `uv.lock`, `Pipfile*`, `Gemfile*`,
  `pom.xml`, `build.gradle*`, `settings.gradle*`, `gradle/**`, `*.csproj`,
  `packages.lock.json`, `composer.json`, `composer.lock`, `mix.exs`,
  `mix.lock`, `go.work*`, `flake.nix`, `flake.lock`, `Package.swift`,
  `Package.resolved`, `Podfile*`, `pubspec.*`, `deno.*`;
- submodules and where packages come from: `.gitmodules`, `.npmrc`,
  `.yarnrc*`, `.cargo/config*`, `nuget.config`, `pip.conf` (a pull request
  that moves a submodule counts as changing `.gitmodules`, wherever the
  submodule is);
- files that run code on a developer's or agent's machine, or in a build:
  `.devcontainer/**`, `.devcontainer.json`, `.vscode/tasks.json`,
  `.pre-commit-config.yaml`, `.husky/**`, `Makefile`, `docs/conf.py`;
- code under a `docs` folder, so it never merges as docs: `docs/**/*.py`,
  `*.js`, `*.mjs`, `*.cjs`, `*.ts`, `*.mts`, `*.cts`, `*.jsx`, `*.tsx`,
  `*.vue`, `*.svelte`, `*.astro`, `*.mdx`, `*.html`, `*.htm`, `*.sh`,
  `*.rb`, `*.php`, `*.wasm` (each as `docs/**/<pattern>`),
  `docs/**/_config.yml` (GitHub Pages), `docs/**/mkdocs.yml` (MkDocs), and hidden files and folders
  (`docs/**/.*`, `docs/**/.*/**`). Documents and pictures there stay docs;
- containers and deploy: `Dockerfile*`, `docker-compose*.yml`,
  `compose*.yml`, `helm/**`, `charts/**`, `k8s/**`, `kubernetes/**`;
- environment files: `.env*`;
- CI and other test and build systems: `.github/**`, `.circleci/**`,
  `.gitlab-ci.yml`, `.gitlab/**`, `Jenkinsfile`, `.buildkite/**`,
  `azure-pipelines.yml`, `bitbucket-pipelines.yml`, `.travis.yml`,
  `.drone.yml`, `.woodpecker/**`;
- agents' instruction files: `CLAUDE.md`, `AGENTS.md`, `AGENT.md`,
  `GEMINI.md`, `CONVENTIONS.md`, `.claude/**`, `.cursor/**`, `.codex/**`,
  `.cursorrules`, `.windsurfrules`, `.windsurf/**`, `.github/copilot-instructions.md`,
  `.clinerules`, `.clinerules/**`, `.roo/**`, `.aider*`, `.continue/**`,
  `.amazonq/**`, `.junie/**`, `.kiro/**`, `.gemini/**`, `.grok/**`,
  `CLAUDE.local.md`,
  and `.mcp.json` (the MCP servers, so the tools, an agent gets);
- Mergepace and owners: `.mergepace.yml`, `CODEOWNERS`.

Every pattern matches in any folder, except `.github/**`, `.circleci/**`,
`.gitlab/**`, `.buildkite/**`, `.woodpecker/**`, `.travis.yml`,
`.drone.yml` and `.mergepace.yml`, which match only at the top of the
repository. File patterns ignore case, and a renamed file counts under its
old and new names.

**Your own risky files.** Write them in **Merging › Risky files**, one a
line. They add to the list above. A folder's name is the folder and
everything in it: `internal/ledger`, `internal/ledger/` and
`/internal/ledger/**` all mean the same, and are saved as
`internal/ledger/**`. The panel says how many files each line covers now. A
line that covers no file isn't saved, so a mistyped name is caught; for a
folder that isn't there yet, write `**/` in front of it. A list saved before
January 2027 took the place of the one above. It still does, and the panel
says so: empty the box and save to have the list above back, then add yours.

**Folders in "touches".** A folder's name there is the folder and everything
in it too, in rules saved before as well. Where a line matches only because
of that, it decides only when it asks for more than the line that would
decide without it, so no rule saved before lets more merge. "Only touches"
reads a pattern as written: write `docs/**`.

**Square brackets.** A pattern matches its own name, so
`app/[slug]/page.tsx` covers the page of that name. `[0-9]` still means one
of those characters.

**Found in your repository.** Mergepace also looks at your repository's own
files and adds what fits, so you don't have to type it. This only ever adds to
the list; it never removes an entry. It reads the default branch, never a
pull request's own branch. What it finds:

- Folders with a `go.mod`, `package.json`, `pyproject.toml`, `Cargo.toml`,
  `Gemfile`, `pom.xml`, `build.gradle`, a `.csproj`, `composer.json` or
  `mix.exs`: their dependency files and lockfiles, database migrations
  (such as `db/migrate/`, `alembic/`, `prisma/migrations/`) and schema files
  are added as risky, and build output and generated code (such as `dist/`,
  `target/`, `*.pb.go`, `*_pb2.py`) as generated. In a repository with several
  packages, each package gets its own entries (`web/package.json`).
- `.gitattributes`: paths marked `linguist-generated` are generated. The file
  itself is risky.
- `CODEOWNERS` (read where GitHub reads it: `.github/` first, then the top
  level, then `docs/`; the first one found counts): every path with an owner
  is risky, and so is the file. A line that only matches everything (`*`) is
  skipped, or every file would be risky.
- Every `docs` folder (`docs/`, `site/docs/`): the code patterns above for
  that folder (`site/docs/**/*.js`), even before such a file exists. Rules you
  saved keep their own risky-files list, so this is how they get code under
  `docs/` counted as risky too.

Lines Mergepace can't read are skipped without a message. At most 200 entries
are kept for each list, the ones closest to the top of the repository. Found
lists cap at 223 entries, with the 23 code-under-docs-folders patterns on
top: each is listed once as `**/docs/<pattern>` for every repository, not
once per docs folder, and `risky_found_off` has the same cap.

The rules use found entries now: a file that matches a found risky entry
counts as a risky file, and a found generated entry as generated. A pull
request that touches a found entry, or code under a docs folder, never merges
as docs or as a small change. It needs what Risky files asks, or what Anything
else asks if that is stricter.

In **Merging › Risky files**, the panel says how many of your files are risky
now, and lists the entries found in your repository, each with the file it
came from and how many files it covers. Code under docs folders is one line.
If Mergepace read only part of a big repository, it says "at least". If it can't read
the repository right now, it says so and keeps using what it found last, with
the date.

Repository admins can take a found entry out: type it, as Mergepace found it,
under **Changed less often** in **Found files that are not risky**. That is
looser, so the panel lists "Looser:" first and saves only when you confirm. Only found entries can be taken out, never a pattern of your own list.
What you took out is saved as the repository's `risky_found_off`.

### Under More: one fold for each setting

Values that aren't about who may merge are on the page each belongs to, and a
rare one is under **Changed less often** in its panel:

- task labels and where tasks come from: **Work**;
- what agents are told: **Agents › Builders** and **Knowledge**;
- how long a task is held and how many agents work: **Agents**, under **How
  much**;
- the daily digest: **Settings › What reaches you**;
- **Folders that need no tests** ([below](#needs-no-tests)) and fixing merge
  conflicts (**A change falls behind or conflicts**): **Merging**;
- **Stop using Mergepace here**: the repository's **Setup** page.

### Undo the last save

After a panel saves, it shows what changed with **Undo**, which puts back the
value saved just before, the same way restoring a version does. A panel with
several questions saves them together, and one **Undo** puts all of them back.
If one of them can't be saved, none is. Only if Mergepace can't put back what
it had already saved does the panel say **Only a part was saved**, with what
is saved and **Undo** for it.
If going back makes anything looser, it lists the "Looser:" lines first and
restores only when you confirm. **Undo** is for the repository's
admins, and Mergepace checks that again when you press it. Older versions of
each value are in **Setup › What changed here**. **Undo** isn't offered when
the server keeps no settings history, or when the rules include this
repository's own file rules; the page says so.

### Which pull requests come from agents

**Merging › For engineers › Which changes come from agents** (under **Changed
less often**) has two lists, **Branches that start with** and **Accounts**, one
entry per line. A
pull request whose branch starts with one of the prefixes, or that one of the
accounts opened, counts as an agent's here and gets the merge rules for
agents.

What you type is added to the server's lists (`agents.branch_prefixes` and
`agents.authors` in its `.mergepace.yml`, `claude/`, `codex/`, `copilot/`,
`cursor/` and `agent/` unless it says otherwise); it never replaces them.
While the repository adds nothing, the section says **From server** and the
fields show the server's lists in grey.

**Save** saves both lists at once and shows the Saved line with **Undo**.
Adding an entry saves straight away: more pull requests then count as
agents'. Taking one off is looser (those pull requests no longer get the
merge rules for agents), so the page lists the "Looser:" lines first and saves
only when you confirm. **Use the server's value** takes off every
entry the repository added, with the same question. An entry that can't be
used (a prefix with a space or starting with `/`, an account name with other
characters than letters, digits and dashes) is marked on its field and
nothing is saved. Only the repository's admins can change the lists, and
Mergepace checks that again when they save; everyone else sees them greyed
out.

## The custom way: rules

On **Merging**, open **Folders with their own rule** and press **Change the rules**, then change, add, move or
remove rules there. **The first rule
that matches decides**; if none matches, the last line ("Everything else")
applies.

A rule matches when all of its filled-in conditions hold:

- **Touches any of:** a changed file matches one of these patterns
  (`migrations/**`, `*.sql`).
- **Only touches:** every changed file matches one of these patterns.
- **Labelled any of:** the pull request has one of these labels.
- **At most lines / files:** lines added plus deleted, files changed.
- **CI:** green (every check finished well) or not green (failed, still
  running, stopped or none yet). **Stopped** means nothing failed, but a check
  was cancelled, went stale or waits for a person to act (GitHub's
  `cancelled`, `stale` and `action_required`): run those checks again, there's
  nothing to fix in the code. `can_merge` answers `"ci": "stopped"` and its
  `why` says so. A failed check wins over a stopped one, and a check still
  running over both. A commit status counts like a check run of its name: a
  green status made after a check of that name was cancelled outweighs it (a
  status that counts, see below), and the same goes on main, where the newer
  of a check run and a status of one name says whether tests fail there.

  Green also means nothing on the commit can still change it:
  - every check the base branch requires (its rulesets or branch protection)
    is on the commit and passed; one that hasn't reported yet counts as still
    running. If Mergepace can't read what the branch requires, CI isn't green,
    and `can_merge` says so: check that the GitHub App can read the branch's
    protection, or, when GitHub's rate limit refused the read, try again in a
    few minutes. A check the branch newly requires is picked up within a
    minute;
  - no check suite is still running (a CI app that has started but not made
    all its checks yet). A suite that stays queued with no checks, as some
    apps leave one for a push they don't build, is ignored after 10 minutes,
    and the merge check is decided again right then. Mergepace then notes
    that the app builds nothing in this repository and stops waiting for
    its empty suites on later commits; the merge check's summary names it
    under "Not waited for". Its first check on any commit ends the note, and
    a check the branch requires from it is always waited for;
  - a commit status that says "success" counts only when someone other than
    these posted it: the pull request's author, anyone who wrote or committed
    any commit of the pull request (bots too, such as an autofix bot like
    `github-actions[bot]`, or `web-flow` for commits made on GitHub's
    website), or an agent account listed in `.mergepace.yml`. GitHub lists
    up to 250 commits of a pull request; past that, the people of those 250
    count. A failing or pending status counts whoever posted it;
  - a required check pinned to an app (in a ruleset or branch protection)
    counts only when that app reports it, as a check run or a commit status;
    the same name from another app or a person doesn't count. A failing run of
    that name from another app still counts as failing.

  So make your CI jobs required checks on the base branch: then a job that
  hasn't started yet holds the merge instead of being missed.
- **Security:** no open alerts, or at least one. Alerts come from Dependabot
  and code scanning. When the GitHub App may not read them, Mergepace treats
  them as possibly open: "no alerts" doesn't hold and "an alert is open"
  does. Give the app read access to Dependabot alerts and code scanning
  alerts so low-risk pull requests don't all wait for a person. After you turn
  Dependabot alerts on, Mergepace counts them within about 5 minutes.
- **Author:** opened by an agent or by a person. A pull request is an
  agent's when its branch starts with an agent prefix such as `claude/`, its
  author is listed in `.mergepace.yml` or on **Merging › For engineers** (see "Which pull
  requests come from agents" above), or an agent claimed its task through
  Mergepace (a task it says it closes or is part of, or one its branch is
  named after), whatever its branch is called and whoever's account opened
  it. One whose [landing label](#land-a-pull-request-without-a-task) counts
  is an agent's too. Anything else counts as a person's. A pull request from a fork
  (another repository, or a fork that was since deleted) always counts as
  opened by a person, whatever its branch, author or task. **Outside its
  task's Paths** below, and [the hold on agent rules and
  CI](#agent-rules-mergepaceyml-or-ci-from-a-task-nobody-allowed), count
  agents' pull requests the same way.

- **Outside its task's Paths:** the pull request changes files outside its
  task's Paths. See below.

### Outside its task's Paths

The condition `outside_paths` ("Changes files outside its task's Paths")
holds when a pull request changes a file that its task's `Paths:` line
doesn't cover. The files its agents added to their claim (`add_files`) count
as inside. It is counted the same way as "Files outside Paths" in the usage
numbers.

- **Its task**, for an agent's pull request (see **Author** above), is the
  issue it closes (`Closes #12`), the task of Mergepace's own it fixes, or
  the branch of the issue it is part of. Otherwise it is the task an agent
  claimed from Linear, Jira or another list, or named itself: the one its
  branch is named after, or the first one it says it finishes (`Fixes
  LIN-482`). A person's pull request, and one that names no such task, has no
  Paths to be outside of: the condition doesn't hold, and the other lines
  decide. The same goes for a task that names no files: no `Paths:` line (or
  `Paths: **`), none that a person kept, and none in the claim it was handed
  out with.
- **Its Paths** are the task's `Paths:` line while the task is in the list
  of tasks, or else the paths of the first claim the task was handed out
  with, read from the claims saved in the database, so a restart or an old
  claim doesn't lose them (a later claim to fix the pull request lists the
  files it already changes, so the first one is used). The files its
  agents added to their claim are read from the database too, so after a
  restart they still count as inside. Without a database, an added file
  counts as outside.
- **When Mergepace can't read the task's Paths** just then (the task is no
  longer in the list of tasks and no saved first claim can be read: there is
  no database, the read fails, or no claim was saved; or that claim listed
  too many paths to keep, so it covers every file; or the task has a
  `Paths:` line Mergepace can't read), or can't read which tasks agents claimed or the files they
  added just then, the condition holds: "Can't tell
  which files are outside #12's Paths just now". It also holds when GitHub
  couldn't list every changed file (over 3,000).
- **The merge rules check lists the files** outside, up to 10, then "and N
  more".

The ready-made answers that let agents merge put this line right after
"Security alert open". Rules you saved as lines before it existed keep exactly
what you saved, and still show as their answer; saving them again adds it.
Sets named by `preset:` in `.mergepace.yml`, and the default, have it at once.

**`@risky`.** In a "touches" list, `@risky` stands for the risky-files list
in force: for now that's the default list, plus the files found in your
repository. The "Risky files" line of the presets uses it, so the line keeps
up when that list grows. Lines you write yourself can use `@risky`, their own
patterns, or both. `@risky` works only in "touches": Mergepace refuses it in
"only touches", and it refuses any other pattern that starts with `@`.

In the rule lines editor (**Folders with their own rule**), ticking **Risky files** under "it changes" saves
`@risky`, not a copy of the list, so the line keeps following the default list
as it grows. Ticking folders beside it adds them and never drops a pattern the
line had. A line saved earlier with a copy of the list says "N new risky
patterns since you saved. Add them?": **Add them** switches it to `@risky`,
keeping every pattern it had, so it only gets stricter. It saves at once when
nothing else on the page has changed; otherwise press **Save**. A copy you
trimmed by hand gets the same note and stays as it is until you press the
button. Under "it only changes", where `@risky` can't go, the box still adds
the list as it is today.

Then one outcome:

- **Agent merges:** the agent may merge it now.
- **Reviewer agent approves:** a reviewer agent approves this exact commit.
  Any of these counts:
  - **Through Mergepace**: the reviewer calls `approve_pr` (connector) or
    `mergepace approve --repo owner/name --pr 42 --head <commit>` with its own
    agent name. It counts when that agent session never claimed a task in the
    repository, so keep reviewer sessions separate from builder sessions.
    Through the connector, the check is by GitHub account, not by name (see
    below). A reviewer started by a launcher gets its own approval key from
    `start_info`, which it sends as `key` to `approve_pr`. A reviewer agent
    you run yourself under the same GitHub account as the builders needs its
    own reviewer key from the repository's **Agents** page.
    "Never" means in the last 180 days, which is how long Mergepace keeps
    its activity log: a session name last used to claim a task longer ago
    than that counts as a reviewer again. Give long-lived reviewers their
    own name and never use it for building.
    The start ID at the end of a name Mergepace started (`builder-a-s-7f3c`)
    is ignored in this check: a session that claimed a task as
    `builder-a-s-1111` can't approve as `builder-a-s-2222` or `builder-a`,
    and the other way round.
    One run Mergepace started is one agent, for claims as for approvals:
    once any name ending in a start ID claims a task (`builder-s-1111aaaa`),
    no other name ending in that start ID (`reviewer-s-1111aaaa`) can
    approve in the repository, through any key or connector account, and
    its earlier approvals stop counting. The refusal names the start:
    approve from another run, not the one that built it.
    An approval under a name that ends with the start ID of another
    account's run is refused, and that session isn't handed the review
    either: approve from your own session's name instead.
    An approval through a key (an access key, or a start key, which counts
    as the access key or CI launcher that made it) is also checked by key: a
    key that claimed a task in the repository, under any agent name, can't
    approve there under any name, and its earlier approvals stop counting.
    So every start of one access key or CI launcher counts as one: when one
    start claims a task, its sibling starts can't approve in that
    repository. Another key of the same person isn't blocked. Approve with a
    key that never claims tasks: a reviewer key made on the repository's **Agents** page, or, for a CI job, the start of a separate
    reviewer launcher that never started builders here.
    The connector and the server-wide access key (`MERGEPACE_API_TOKEN`) are
    checked the same way. Through the connector, approvals belong to your
    GitHub account, not to the agent name: once any of your connector
    sessions has claimed a task in a repository, approvals through the
    connector from your account don't count there, under any name, and the
    ones it made earlier stop counting. If you run builders and reviewers
    through one connector sign-in, a reviewer started by a launcher gets its
    own approval key (above); for a reviewer you run yourself, make a reviewer
    key on the repository's **Agents** page. All reviewer starts of one launcher
    count as one reviewer, so a pull request that needs two reviewer agents
    still needs a second launcher or a person. Once the server-wide access key
    has claimed a task in a repository, it can't approve there either.
    It needs the server's database (the record of who claimed what, by name,
    by key and by account); without it, these approvals don't count. Agents
    choose their own names, so renaming a session doesn't get around this.
    Use "People approve" when a different *person* must review it.
  - **Only another person** (`review.other_person`, **Merging › Whose approval counts**,
    off by default; repository admins change it): when on, an approval
    from a person who built the pull request doesn't count. Who built it:
    its author, and the person behind each claim of its work: the claim of
    the task its branch or description names, and every claim on the
    files it changes that was held from 24 hours before it was opened
    (the longest a claim may last) until now. Claims can't overlap, so these are the
    claims of its work, whatever the branch or description says. While
    it's on:
    - an approval through Mergepace doesn't count if it comes through a key
      one of them made, or from their connector session;
    - their own GitHub review and their `Review on` comment don't count
      either;
    - an approval through a key without a known maker (the server-wide
      access key, keys made without sign-in) doesn't count, since it can't
      say whose it is;
    - an agent's pull request no claim leads to (by files, or by the task it
      names when that task's claim covers one of its files), one
      a claim through a key without a known maker leads to, or one with
      more files than GitHub lists (3,000), has builders Mergepace can't
      tell: no approval through Mergepace counts on it. Approve it on
      GitHub from another person's account.

    Mergepace keeps who made the key behind each claim, and the files each
    claim covered, for this. A solo owner's second key counts while it's
    off. Like the session check, it needs the server's database: while who
    built a pull request can't be read, nothing is decided for it. On a
    server without a database, Only another person decides nothing at all
    ("Can't tell: Mergepace's database is down"): ask whoever runs
    Mergepace to set up its database (`DATABASE_URL`), or turn Only another
    person off in **Merging › Whose approval counts**. The
    same if more than 1,000 claims on its files (or 50,000 claims in all)
    were held while it was open: open a new pull request with the work.
    Turning it off is shown as "Looser:".
  - A **trusted reviewer account** (listed under **Reviewers you trust** in **Merging › Whose approval counts**, e.g.
    `coderabbitai[bot]`) approves the commit on GitHub. It counts as a
    reviewer agent, never as a person. An account that isn't a bot counts
    only while it has write access, so nobody who takes over a renamed or
    deleted login can approve with it. On a pull request of 250 or more
    commits, only a bot account counts (and not one that made a listed
    commit). You type these there, for example from the
    accounts that reviewed this repository's pull requests in the last 30
    days, apps first, at most 20; accounts that built pull requests aren't
    offered. Accounts already saved are always ticked. If an account isn't
    listed, open **Type an account**. Ticking a new account is shown as
    "Looser:" before it saves; unticking one saves at once.
  - A comment `Review on <commit SHA>: Approve` on a line of its own, from
    another GitHub account with write access.
  - A person with write access approves it on GitHub.

  **Every approval ends when the base branch changes.** An approval through
  Mergepace (`approve_pr` or `mergepace approve`) counts only while the pull
  request still merges into the branch it was approved on: point the pull
  request at another branch and it stops counting, even with the same
  commit, because what would merge is no longer what was reviewed. A
  reviewer agent's approval of that commit is refused at first, with "Pull
  request #N now merges into <branch>, not the branch you reviewed it
  against. Review it again against <branch>, then approve it". Once the
  reviewer has reviewed it again against the new branch, approving again
  counts, with no new commit needed; so does a person's approval on GitHub.
  Mergepace can't see whether the reviewer really reviewed again, so that
  refusal is the only guard: the reviewer must review first. If the pull
  request's history can't be read, the approval is refused too ("Try again
  in a few minutes"). A `Review on <commit SHA>: Approve` comment counts
  only when the pull request's history shows no change of base branch after
  it; when Mergepace can't read that history just now, the comment doesn't
  count until it can. Approvals made through a CI
  launcher stop counting once that launcher is removed. Approvals made through Mergepace
  before it kept the branch count only while the pull request merges into
  the default branch and its history shows no base change since. An
  approval on GitHub (a person's or a trusted reviewer account's) counts
  only when the pull request's history shows no change of base branch at or
  after it, even when the branch's rules don't turn on GitHub's "Dismiss
  stale pull request approvals"; when Mergepace can't read that history
  just now, it doesn't count until it can. So a stacked pull request that
  GitHub points at the default branch after the pull request below it
  merges needs approving again. When approvals are left out because the
  history can't be read just now, a refused merge (`can_merge` and the
  merge check) says "Not decided on approvals: Mergepace couldn't read
  whether the base branch changed after they were given, so they don't
  count. Try again in a minute."

  **An approval can count after main is merged in** (off by default). On
  **Merging › Whose approval counts**, under **Changed less often**, answer **Yes** to **After main is merged in** (or
  set `merge.approval_carries_over: true`). Then, when a reviewer approved
  an earlier commit through Mergepace and the only new commits since merge
  the base branch in, with the pull request's own changes exactly the same
  (the same files, the same changes in each), that approval still counts
  for the new commit, so no reviewer is started again. Tests must still
  pass on the new commit, every other rule still applies, and Mergepace
  merges only that exact commit. The merge check and `can_merge` say so in
  one line: "Approved on 1a2b3c4; since then only `main` was merged in."
  A merge that resolved a conflict, any other new commit, a rewritten
  branch, or anything Mergepace can't read or tell means no carry-over: a
  reviewer looks at the new commit, as with the box off. Only approvals
  made through Mergepace carry over, not GitHub reviews or `Review on`
  comments. Turning it on is looser, so the page lists "Looser: An
  approval counts for a new commit that only merges the base branch in,
  when the pull request's own changes are the same." before it saves. An
  organization or project that locks it, or sets it "only stricter" and
  off, keeps it off. A value Mergepace can't read counts as off. A repository the app is installed on from now on
  starts with it on, saved as its own setting beside Low by "Mergepace (new
  repository)", unless a level above locks it off or allows only stricter;
  repositories already connected, and any value not set, stay off.

  **A pull request whose history is too long gets no approval.** Mergepace
  reads up to 1,000 events of a pull request's history (comments, pushes,
  label changes and the like) to see whether its base branch changed. Past
  that it can't tell, so no new approval counts: not a `Review on`
  comment, not on GitHub, and approving again doesn't help. An approval
  made through Mergepace and saved with the branch it was approved on still
  counts while the pull request merges into that branch. Open a new pull request, or have someone
  who can bypass the branch's rules merge it by hand. A refused merge says
  so: "Not decided on approvals: this pull request's history is too long
  for Mergepace to tell whether its base branch changed after they were
  given, so they don't count. Open a new pull request, or have someone who
  can bypass the branch's rules merge it by hand."

  **A pull request with more than 1,000 reviews isn't decided.** Mergepace
  reads up to 1,000 reviews, and past that it can't read the newest ones (a
  newer "changes requested" could be among them), so no review counts and
  Mergepace doesn't merge it: open a new pull request, or have someone who
  can bypass the branch's rules merge it by hand. Its merge rules check
  fails, titled "Can't tell: too many reviews to read", so while the check
  is required GitHub refuses the merge too; `can_merge` gives the same
  reason (the API answers `409`). The same goes for a pull request whose
  builder Mergepace can't tell (too many claims while it was open, with
  Only another person on): "Can't tell: who built it". And
  with Only another person on, a server running without a database
  decides nothing, since it keeps no record of who claimed what: "Can't
  tell: Mergepace's database is down". Ask whoever runs Mergepace to
  set up its database (`DATABASE_URL`), or turn Only another person off
  in **Merging › Whose approval counts** and have a person approve on GitHub. In Watch only
  the check stays neutral, as it always is there.

  **How many:** "Reviewer agents" next to the outcome asks for 1 to 5
  different reviewers (1 when left empty). Each session name and each GitHub
  account counts once, however many times it approves: one reviewer session
  approving twice, or one account approving on GitHub and also commenting,
  is still 1. An account and its own sessions through Mergepace (`rev` and
  `rev/reviewer`) are one reviewer too: `rev` approving on GitHub, by comment
  or as a trusted account, plus `rev/reviewer`, is 1. All connector sessions
  of one account count as one reviewer: `rev/a` and `rev/b` are 1, and so are
  two start IDs of one name (`rev/reviewer-s-1111` and
  `rev/reviewer-s-2222`). One run Mergepace started is one reviewer,
  whatever names or access keys it uses: names that end in the same start
  ID (`reviewer-s-1111aaaa` and `reviewer-2-s-1111aaaa`) count once, even
  through two different access keys. A renamed account is still one
  reviewer: its approvals on GitHub and its sessions under the old login and
  the new one count once together. Otherwise each access key still counts
  on its own.

  An approval that adds no reviewer this way (another start ID of a name
  that already approved the commit and still counts, another name of the
  same run, another name through the same access key, or another connector
  session of the same account) is answered `"status": "same_reviewer"`
  instead of `"approved"`, with `counts_with` (the earlier approval's name)
  and a `message` saying what's needed next: if the pull request still
  needs another reviewer agent, a session with another name, through its
  own access key (for another name of the same run: another run, and the
  message names the start, e.g. "the same run, start s-1111aaaa"). `mergepace approve` prints that message instead of "Approved
  pull request …". Only earlier approvals that still count are compared: one
  whose session has since claimed a task, or whose key's maker lost write
  access, doesn't make the next approval "the same reviewer". When the
  approval Mergepace keeps for your name and key is an earlier run's under
  that name, the new approval is `same_reviewer` too, and `counts_with` names
  that earlier approval: approve from a run under a name that hasn't approved
  the commit yet. An approval that is taken but doesn't count now, for a
  reason of its own (for example, its session claimed a task in this
  repository), is answered `"status": "not_counted"` with a `message` saying
  why. It adds no reviewer, and it isn't the same thing as `same_reviewer`:
  no earlier approval is involved.

  Each reviewer launcher is one reviewer. An approval a run makes with the
  approval key `start_info` gave it is kept under its launcher's own name:
  the name the run typed with the launcher's ID added (`rev/reviewer-s-1111`
  of launcher `l-1a2b` is kept as `rev/reviewer@l-1a2b-s-1111`). Runs of
  one launcher count as one reviewer, whatever names they type; runs of two
  different launchers count as two, even when they type the same name. An
  approval of that launcher's runs without the key still counts with the
  launcher's as one reviewer.

  Once a reviewer Mergepace started has approved a commit and the rule needs
  another reviewer agent, Mergepace starts the next reviewer through another
  reviewer launcher, if one is connected: the strong one first when the
  pull request is risky (risky files or a security alert), otherwise the
  standard one first. It never starts the launcher that approved again for
  that commit, and starts each other launcher at most once for it. With no
  other reviewer launcher, Mergepace starts no more reviewers for that
  commit: they would count as the same reviewer. Once the base branch
  changes, Mergepace can start one again. The repository's board says so ("#42 was approved by
  a reviewer Mergepace started; another start would count as the same
  reviewer: pick another account for a reviewer on the Agents page."), and
  Stuck now lists the pull request with that reason instead of "no reviewer
  has been started". The commit then waits for another reviewer (one with its
  own reviewer key, another GitHub account, a trusted reviewer account) or a
  person.

  So with one reviewer launcher (the usual "one routine for all roles"), a
  rule that needs 2 or more reviewer agents (such as one for risky files)
  can't be met by Mergepace's own starts alone: they all count as one
  reviewer. A second reviewer launcher (a separate routine that starts only
  reviewers, see [launchers](launchers/README.md#a-second-reviewer-launcher))
  is one way on. Stuck now (on the repository's page and in `repo_status`) says
  so plainly: "PR #42 needs 2 reviewer agents, but Mergepace's own starts
  count as one, and one of them already approved it (1 so far)." When that
  pull request isn't listed on its own yet, the board's line for it says
  "#42 needs 2 reviewer agents, but Mergepace's own starts count as one."
  Either way, every author gets the same fix: "Pick another account for a reviewer on the Agents page, or lower the rule to 1 reviewer agent." The
  page links the **Agents** and **Merging** pages; `repo_status` adds their
  addresses. The agent plan counts such a pull request as one missing
  reviewer (a gap), even when nothing else waits for a review. One
  start still counts as one reviewer: nothing gets looser by itself.

  **Setup** shows the same as a step to fix while a merge rule needs 2
  or more reviewer agents and no other reviewer can approve here (no
  second reviewer account, no trusted reviewer account), with links
  to the **Agents** and **Merging** pages. It reads the merge rules as the
  merge decision does; while they can't be read the step shows as unknown.
  Once another reviewer can approve, the step shows as done and says what
  counted: a second reviewer account, or a trusted reviewer account
  (so an old account you no longer use is easy to spot).
  Repositories whose rules need 1 reviewer agent don't see it. The rule lines editor
  shows the same as a hint while you edit a line, see "What is in force now".

  **Approvals through an access key** (the API or `mergepace approve`):
  - Making an access key needs write access to the repository, and the key
    can approve only while the person who made it still has write access.
  - All approvals through one access key count as **one** reviewer, whatever
    agent names are sent with them. That reviewer is in the group of the
    person who made the key: `rev` approving on GitHub plus `rev`'s key is
    still 1.
  - One person's separate keys count as separate reviewers. Give each
    reviewer its own key.
  - The server-wide access key (`MERGEPACE_API_TOKEN`) counts as one reviewer of
    its own, whoever uses it. With the GitHub App the server won't start
    with it unless `MERGEPACE_ALLOW_SHARED_TOKEN=1` is also set, and even
    then it can't approve.
  - An approval through an access key made after sign-in is stored as
    `<login>/<name>` (the login of whoever made the key), so it counts
    with that login's own GitHub approval: 1 reviewer. Only the
    server-wide access key and access keys made without sign-in keep the bare name, and a
    bare name never joins the GitHub account with that login. Give each
    reviewer its own access key if they must count apart. Old approvals sent
    with a bare name and not tied to a key no longer count.
  - A key whose maker has lost write access, a key made before approvals were
    tied to whoever made it, and a key made without sign-in (on a server
    with sign-in) can't approve. The answer says what to do: "Make a new
    access key", or ask someone with write access to make one.

  The merge check and `can_merge` name each counted reviewer after
  "Approved by": `rev/reviewer (through Mergepace)` (an account's connector
  sessions together, like `rev/a, rev/b (through Mergepace)`), `reviewer (through an
  access key made by rev)` (or `reviewer (through a person's access key)` when
  the name was sent without the maker's login) or `reviewer (through the
  server-wide access key)`. On a server
  without sign-in, each key counts as one reviewer of its own:
  `reviewer (through an access key made without sign-in)`.

  Until enough have approved, the answer says, for example, "2 reviewer
  agents approve (1 so far)". Use 2 on a repository where agents open pull
  requests under the only person's account, so "People approve" can never be
  met there: two separate reviewers must then approve, each through its own
  key (or from its own GitHub account). Two keys of one person still count
  twice, so give each reviewer its own key and never use it for building.
- **People approve:** this many people with write access approve this exact
  commit on GitHub.
- **Don't merge:** nobody merges through Mergepace; a person can still change
  the rules or merge by hand.

Approvals never count from: the pull request's author, anyone who wrote or
committed any commit in it (not only the latest), bots (`…[bot]`), the agent
accounts listed in `.mergepace.yml` (`agents.authors`), or people without
write access. Edited comments don't count either (anyone with write access
can edit a comment). A reviewer who clicks "Update branch" becomes the
latest commit's author, so their approval doesn't count.

GitHub lists at most 250 commits of a pull request: with that many, not
everyone who made them can be told, so no person's approval counts (open a
smaller pull request). Trusted reviewer accounts that aren't bots don't count
either, and a trusted bot that made one of the commits listed can't approve;
other trusted bots still can. A commit whose author and
committer emails link to no GitHub account can't be tied to anyone, so it
rules nobody out; to close that gap, turn on "Require approval of the most
recent reviewable push" in the branch's protection rule or ruleset on GitHub.

Draft pull requests are never allowed until they're marked ready. When
GitHub lists fewer files than the pull request changes (it stops at 3,000),
"touches" holds, and "only touches" and a file limit (`max_files`) don't,
so the rules fail closed.

A pull request that moves a submodule counts as changing `.gitmodules`: a
one-line pointer change can bring in any code, so "touches" a list naming
`.gitmodules` holds and "only touches" doesn't. GitHub shows a submodule only
in a file's diff; when it leaves the diff out (pictures and other binary
files, very large changes), Mergepace looks the file up in the pull request's
latest commit and, for a removed file, in the commit the pull request merges
into. A removed file counts as a submodule only if it was one in that commit.
If a commit can't be read in full, every file it can't type counts as a
submodule (fail closed).

**Careful with rules that loosen for a label or for "opened by a person":**
anyone can open a pull request that looks like a person's: an agent can
name its branch without the prefix, work under an account you haven't
listed, or open it from a fork, and it can add labels too. So use a label
or "opened by a person" only to ask for more (more approvals, or never),
never to let a pull request merge more easily.

The same goes for "opened by an agent": when Mergepace can't read which
tasks agents claimed just now, it counts the pull request as an agent's. So
use "opened by an agent", like "opened by a person", only to ask for more,
never for a line that lets a pull request merge more easily than your other
lines.

## Agent checks

Agents can report the checks they ran on a pull request's latest commit
(gofmt, vet, tests…) with `report_checks` or `POST /api/v1/checks` (see
[the connector](connector.md#agent-checks)). `can_merge` and the merge rules
check show them: "Agent checks on 0123456789ab: `gofmt`, `vet`, `tests`
passed, reported by `octo/builder-a`." A new push makes earlier reports stale: only
the reports on the latest commit count.

By default they are only shown. To require them, answer **Yes** to **Checks an agent ran** under **Changed less often** in **Merging › Whose approval counts** (or set
`merge: {agent_checks: true}`; admins only). Then, on top of what its line
asks, a pull request merges only once at least one check was reported on its
latest commit and every reported check passed:

- none reported yet: it waits, and `can_merge` says to report them;
- one failed: it can't merge until a fixed commit's checks pass;
- one reported as not run here (`skipped`: the agent couldn't run it, for
  example with no Docker in its container): it counts once CI passes on the
  same commit (a trusted status included), as CI ran it. Until then it
  waits, and `can_merge` says "not run here, and CI hasn't passed on this
  commit", not to fix it. Every check not run here with no CI passing still
  waits;
- Mergepace can't read them (no database, or it doesn't answer): nothing
  merges until it can.

It applies to every pull request, people's too, and to every line that lets
one merge. It never replaces CI or approvals: failing tests still block, and
a line that needs a reviewer agent or people still needs them. Turning it off
is looser, so the page lists "Looser: a pull request no longer needs the
checks agents report on it to pass." before it saves. Picking an answer,
an answer or a ready-made team keeps it as it is.

## Needs no tests

Some folders hold changes no test runs on, such as `docs/` or `assets/`. A
pull request that only changes those folders would otherwise wait forever
for tests. **Folders that need no tests**, on **Merging**, lists the
folders whose changes may merge when no check at all ran on them within 15
minutes of the last push. Everything else the rules ask (a reviewer agent, a
person's approval) still applies, and a change to a risky file always needs
tests. Mergepace treats such a pull request as one whose checks passed:
when the rules allow it, Mergepace merges it (if it merges your agents' pull
requests), starts a reviewer agent when the rules ask for one, and counts it
as ready. One changed file outside the list, or any check that fails or is
still running, keeps it waiting for tests. It is empty by default: every
change needs tests.

To add folders, open **Needs no tests**, tick them in the folder list (two
levels show; **Show folders in …** opens deeper ones, and **Type a folder**
is there for one that isn't listed), then press **Add**. A folder that holds
risky files, such as `.github/`, can't be ticked and says why. Adding is
looser, so the page lists "Looser: changes in these paths may merge with no
tests: docs/**." first and saves only when you confirm; when a save
makes several things looser, this line comes first. **Remove** next to a
folder is stricter: it saves at once and shows "Saved: Needs no tests:
docs/, assets/ → docs/ · Undo". Only the repository's admins can change the
list. Picking an answer, saving another panel or saving the rule lines keeps it as it is.

The server's minimum decides which folders can count at all: by default it
lists none, so the list changes nothing until whoever runs the server adds
folders to `needs_no_tests` under `lock.merge.floor`, and the fold says so.
In `.mergepace.yml` the list is `merge.needs_no_tests` ([settings
file](guide/reference/settings-file.md)).

## Trying it

**A pull request's own page** shows what its merge waits for: which rule
matches it, what it needs, and whether it can be merged now. Its answer is the
one agents get from `can_merge`: while the repository is paused, its mode is
Watch only or Hand out work, tests fail on main, merging is stopped after a
bad merge, the merges-per-hour limit is reached, or changes were asked, it
says the pull request can't be merged yet and why, even when the rules alone
would allow it.

Changes are asked on a commit by a review asking for changes, or by an
unedited comment from an account with write access with the line
`Review on <commit SHA>: Request changes` on a line of its own. That line
may also start with one word before "review", as a second reviewer may
write it (`Second review on <commit SHA>: Request changes`); it holds the
pull request the same way, and Mergepace starts a builder to fix it.
Only a request for changes is read that way: an approval is only ever the
exact `Review on <commit SHA>: Approve` line.

Each person's own verdict counts, as for reviews. A request for changes
holds until the account that asked approves (a review, or
`Review on <commit SHA>: Approve`), the review is dismissed, or a new commit
with a change of its own is pushed. A new commit that only merges the base
branch in doesn't lift it: while every commit since the request only merged
the base branch in and the pull request's own changes are the same (the
check an approval's carry-over makes, whether that box is on or not), the
request still holds, and the builder is still started to fix it. A merge
that resolved a conflict lifts it, as any other change does. When Mergepace
can't read how the branch moved, the request holds, and the answer says so:
"rev asked for changes: the builder pushes a fix first. They asked on
1a2b3c4, and Mergepace can't tell whether the commits since only merged
`main` in, so the request still holds." Mergepace doesn't bring a pull
request with changes asked up to date itself: its builder fixes what was
asked first. Someone else's approval, by comment or by review, doesn't lift
a request.
All the agents an account runs post as that account, so they count as one:
a reviewer agent's second look lifts its own first one. An edited verdict
comment asks for nothing, so it only lifts its own author's request. While a
request holds, the answer names who asked and what lifts it, for example
"rev asked for changes on 1a2b3c4d5e6f: the builder pushes a fix first."
and "A new commit that fixes what was asked, or "Review on <commit SHA>:
Approve" from rev."

Outside **Full**, the answer always stays "can't be merged yet". When the
rules alone would allow the pull request (and it isn't paused), it says that first: "Mergepace is
watching: the rules would allow this." in Watch only, "The rules would allow
this." in Hand out work (people merge it). While the mode can't be read, it
adds neither.

## Kinds of reviewers

Where kinds of reviewers are on (**Agents › Reviewers**, under **Kinds of
work**; see [Kinds of work](guide/concepts.md#kinds-of-work)
and the [kinds design](design/kinds/README.md)), a pull request that changes a
kind's files, or has its labels, gets a reviewer of that kind beside the
general one. A kind whose approval is **needed** (the default) must approve
the exact commit, **on top of** what the rules above ask: turning a kind on
only ever makes merging stricter.

A kind's files are an admin's: picked when adding it, or proposed by one of
the team's agents (only patterns that match files on the default branch are
kept) and accepted under **Needs you**. A proposal never changes them by
itself, and one that takes files away from a kind that is on lists what gets
looser first.

- A kind's approval is given through `approve_pr` by a run Mergepace
  started for that kind, with the approval key `start_info` gives it.
  Which kind it counts for comes from the run's own start, never from what
  the agent sends.
- One kind's approval counts for that kind only: never for another kind,
  for the general reviewer, or toward "two reviewers".
- A person's approval on the code host counts for every kind.
- The rule against approving your own work holds for each kind, as for the
  general reviewer.
- After a new commit, a kind reviews again only when one of its own files
  changed since it approved. Otherwise its approval stays, with no setting
  to turn on. It is asked again when the kind itself changed (its text,
  files, labels or size), when the pull request now merges into another
  branch, when the branch was rewritten, and whenever Mergepace can't list
  every changed file. A kind that only labels call reviews every new commit
  that changes a file. Merging `main` into the branch counts what `main`
  changed too. The general reviewer's approval never stays this way.
- A kind asks for changes with `request_changes`, on the exact commit it
  read, with its findings; never with a comment, since every agent may
  write as one account. Its kind comes from the run's own start, as for an
  approval. A needed kind's request holds the pull request until the same
  kind approves a later commit, or a person approves: the general
  reviewer's approval doesn't lift it. A builder is started to fix the
  findings, which it gets as outside text. After a new commit the kind is
  asked again, and its request stands until it answers. The request is
  saved, so a restart keeps the hold; while saved requests can't be read,
  the pull request waits.
- An **advice only** kind sends its findings with `request_changes` too:
  they show on the merge check, and nothing waits for them.
- **Try the app** starts advice only; an admin may make it needed, and
  then it approves and asks for changes as every needed kind does. When it
  couldn't start the app, it says so ("couldn't try it"): that is neither
  an approval nor a request for changes, and no builder is started. The
  check says "Try the app: couldn't start it". Advice only, the pull
  request goes on; needed, it waits, and Today › Needs you says why, with
  **Connect an agent**, or approve it yourself. After three pull requests
  in a row that it couldn't try, one Needs you row says so for the
  repository. It never turns itself off.
- A list of changed files that couldn't be read whole calls every needed
  kind.

The merge rules check has one line for each needed kind the pull request
calls ("✓ Database: approved", "✓ Database: approved 4f2a91c, none of its
files changed since", "! Database: waiting for its review (2 of its files
changed)", "✗ Database: asked for changes on 4f2a91c"), and while only kinds
hold it, its first line says which review it waits for, or which kind asked
for changes. The findings are under "For engineers". When no agent can do a kind's review (it needs a
strong agent and no strong reviewer connection works), Today › Needs you
says so for that pull request, with **Add a strong reviewer**, or approve
it yourself.

## How agents use it

The default instructions agents get with each task say: open the pull
request, wait for CI, then ask Mergepace, and merge only if allowed, and
only the exact commit the answer names (`head`; `merge_with` shows how, e.g.
`gh pr merge 42 --squash --match-head-commit <head>`, with a merge method the
repository allows), so a later push can't
slip in. A "not yet" answer is reused for 30 seconds; a "yes" is always read
fresh.

- Connector: `can_merge` with the pull request number, and optionally the
  session's `agent` name.
- Command line: `mergepace can-merge --repo owner/name --pr 42` (exit 0 when
  allowed, 3 when not yet); `--agent` (default `MERGEPACE_AGENT`) is optional.
- API: `POST /api/v1/can-merge` with `{"repo": "owner/name", "pr": 42}`, and
  optionally `"agent": "builder-1"`.

The `agent` name changes nothing in the answer: it only records who asked,
so the stats can count the pull request for that agent.

## Enforcing them: the merge rules check

With the GitHub App given **Checks: read and write**, Mergepace posts a check
named **Mergepace merge rules** on each open pull request's latest commit. It
updates it when the pull request, its reviews, its comments, its CI or the
repository's security alerts change, and when you save the rules. Every 15
minutes it also looks again at pull requests whose check is green or waiting
(up to 200), and when the server starts it looks at the open pull requests of
the installed repositories (up to 50), which catches what no event reports (a
reviewer losing write access, a delivery missed while the server was down). If
GitHub can't be read, it tries again after 30 seconds, then longer.

When Mergepace has a public address, the check's **Details** link opens the
pull request's why page (what happened to it, and why it can or can't merge),
and the check's text ends with the same link ("Why it waits", or "See it on
Mergepace" once it is ready) and "See the rules". Pull requests that are
already open get the link the next time their check is posted; Mergepace
doesn't post them again just for it.

When a change can change what may merge (the merge rules, risky files,
reviewers, how agents are told apart, a lock, a repository moved into or out
of a project, a project deleted), Mergepace first turns each **Success** it
posted there to **In progress**, titled "Waiting: rules changed, checking again",
so nothing merges on the old answer; then it checks each open pull request
there again (up to 1,000 a repository), those it turned to **In progress**
first, as fast as GitHub allows. A change to an organization's settings
does this for each of its repositories, and so does deleting an
organization's data (its repositories' and projects' settings go with it). While GitHub refuses or limits the
check, the **Success** results stay as they are until it can post again.

Mergepace notes each **Success** in the database before it posts it (if the
database can't be reached, it posts nothing new and tries again), and notes
the change with the save. So whichever server copy posted a result, and after
a restart, the change still finds it, and a change left halfway is finished
by any copy within a few minutes. A change counts as done only once every
pull request it queued has been checked again, so when a server stops first
(a deploy), another copy checks them all again, people's pull requests as
well as agents'. Each
copy also looks every minute for a **Success** decided on settings
older than those in force, and checks that pull request again.

- **Success:** the rules allow merging it now: "Ready to merge". Where
  something the rules don't look at still stops it, the title says that
  instead, and the check stays **Success**: "Waiting: it conflicts with
  main" (GitHub can't merge it until the conflict is fixed) and "Waiting: a
  reviewer asked for changes" (Mergepace merges nothing while changes are
  asked). Where your rules ask for no review, its text says "Tests passed,
  and your rules ask for no review here."
- **In progress:** it waits for tests, an approval, a ready-for-review draft
  or a hold. The title says for what, and whether a person has to act:
  "Waiting: tests are running", "Waiting: a reviewer agent must approve"
  (where Mergepace can start a reviewer; elsewhere "Needs a person: start a
  reviewer"), "Waiting: a reviewer agent is reviewing it" (a reviewer's run
  was started or handed it: "A reviewer agent is reading it."), "Waiting: a
  reviewer asked for changes", "Needs a person: approve it", "Needs a person: 1 of 2
  approved", "Waiting: main is broken since 14:05 UTC", "Can't tell: main's
  tests couldn't be read". A pull request that conflicts with its base branch
  says "Waiting: it conflicts with main" instead of waiting for tests or a
  reviewer agent: it can't merge until main is merged into its branch and the
  conflict is fixed, and GitHub starts no pull request tests on it before
  that. `can_merge` says so under `needs` while it waits for tests.
  Mergepace writes the check again when a reviewer that can start is added,
  when a reviewer's run starts on it or is handed it, and when a reviewer
  asks for changes: a burst of these makes one new check.
- **Failure:** the rules don't allow merging it as it is. When tests are what
  stand in the way first, the title says so ("Blocked: tests failed",
  "Blocked: tests didn't finish", "Blocked: tests were stopped") and the text
  names the check that failed, with a "See what failed" link; a rule that
  lets nothing merge says "Blocked: your rules say nobody merges this".
  `can_merge` says under `needs` what comes next: "Its tests fail. Fix them
  on its branch, then ask again when they have finished." when only the
  failed tests stand in the way, "No tests have run on this commit. Start
  them, or add a test run, then ask again." when no test ran on it at all,
  "Its tests were stopped. Run them again." when they were stopped or
  cancelled, and "These rules don't allow merging it. A person can change
  the rules." only when the rules wouldn't let it merge with passing tests
  either.

The check's text says why in a sentence or two, then **Next:** (what
happens next, and who does it: "Nothing to do. Mergepace merges it.", or "A
person with write access merges it." where people merge), then a list of
the facts (tests, approvals, changes asked, the pull request checklist's
reminders). The rule that decided, where it comes from, the commit, the
rules' own words and the principles are folded under **For engineers**. It
never names who approved: the check is public, so it says "a reviewer
agent". `can_merge` still says who approved, for those who may ask it.

The "Waiting: rules changed, checking again" check links to the pull
request's why page too.

When a pull request is merged or closed, by Mergepace, an agent or a person,
its check ends once with its last word, so it never stays on "Waiting":

- **Merged:** shown as **Success** only when Mergepace's last result on that
  same commit already allowed merging it; otherwise as **Failure**.
- **Closed without merging:** always **Failure**. If the pull request is
  opened again, Mergepace checks it again and posts that result instead, so it
  can't merge before then.

A check counts for every pull request with that commit as its latest, and a
required check passes on **Success**, so an ended check never lets another
pull request on the same commit through. While another open pull request has
the same latest commit, Mergepace leaves the check as it is. Ending a check
is one write, from GitHub's "closed" event, with nothing read first; it's
noted in the database, so another server copy or a restart doesn't post it
again, and a settings change no longer holds that pull request. Pull requests
merged or closed before this, or whose check Mergepace never posted, are left
as they are.

### Principles on the check

When the repository has [principles](agent-rules.md#principles-rules-that-are-checked),
the check lists each one that isn't Advise, one line each, under
**Principles**, whether a rule or the reviewer checks it:

- ✓ **Tests with code**: it passes, or says "not touched" when none of the
  files it looks at changed.
- ⚠ **Small pull requests: 812 lines (most 400)**: a **Warn** principle
  fails. The line shows; the merge goes ahead.
- ✗ **Outside calls through internal/integration: `net/http` added in
  internal/web/foo.go:12**: a **Block merge** or **Send back** principle
  fails. The check is **Failure** ("Blocked: fails “…”") and Mergepace
  doesn't merge that commit. Push a commit that passes.
- … **Clean code: waiting for review**: a principle the reviewer checks
  has no answer on this commit yet. A **Block merge** or **Send back** one
  keeps the commit from merging until a review answers it, and keeps the
  check **In progress**; a **Warn** one only shows. Mergepace starts a
  reviewer to answer it ([below](#reviewer-answers)).

- … **Tests with code: Mergepace can't tell the tests in these files, so a
  reviewer checks it**: the change is in a language whose tests Mergepace
  doesn't know, so a reviewer answers this one, as for the line above. See
  [Which files count as code and tests](#which-files-count-as-code-and-tests).

A principle checked both by a rule and by the reviewer fails if either
fails.

### Must read on the check

When the pull request's task was claimed through Mergepace and its agents
[must read](agent-rules.md#must-read-skills-and-documents) a skill or a
document, the check lists each one its builder gets, under **Must read**:

- ✓ **Read: Database guide 4f2a91c**: an agent working on the task got
  that version's text. This is a receipt: it shows the text was received,
  not that it was followed. Whether it was followed is the reviewer's work.
- ✓ **Read: Database guide 4f2a91c (only its first 200 KB: the rest is
  cut, so it wasn't read whole)**: the text is longer than Mergepace serves
  in one answer. Reading that first part counts as received, since nothing
  more can be read.
- ✗ **Not received: Database guide (version 4f2a91c). Next: the agent
  reads it and checks its change.** What happens next is the level's
  choice for "When a must-read wasn't received", the same as for a
  principle:
  - **Send it back** (the default): Mergepace doesn't merge the commit and
    sends a builder back to read it.
  - **Block the merge**: Mergepace doesn't merge the commit until an admin
    presses **Let it merge** under **Today › Needs you**.
  - **Warn** (shown as ⚠): only the line shows. The merge goes ahead.

  Reading the text with `get_reference` and asking `can_merge` again is
  enough: no new commit is needed. `can_merge` lists each one under
  `must_read_received`, with `received` true or false.
- · **Database guide 4f2a91c: marked after this started, so nothing waits
  for it**: the work started before the text was marked.

Nothing is held for a pull request a person opened when no agent claimed
its task. A must-read whose text Mergepace can't read (never read from its
source, or its connection no longer serves the repository) holds nothing
and isn't listed. Admins get a **Needs you** item for it on Today instead,
with **Open Merging**.

#### Which files count as code and tests

"Code without tests" finds the repository's code and test files from its
default branch, never from a pull request's own commits: `**/*.go` and
`**/*_test.go`, `**/*.ts` and `**/*.test.ts`, `**/test_*.py`, and so on. The
first time, it uses everything it finds. After that:

- A new kind of code file (say the repository adds Python) counts at once:
  changing one needs a test too.
- A new kind of test file (say `*.spec.js` files appear) doesn't count until
  an admin accepts it, because counting more files as tests could let a pull
  request through that failed before. Until then the check's line says so:
  "web/b.js changed and no test file did (web/b.spec.js is a new kind of test
  file, `**/*.spec.js`, that counts once an admin accepts it)". It shows in
  **Needs you** on Today (and on Home) as "Looser: New test
  files found: `**/*.spec.js`. Accept to count them as tests." An admin
  presses **Accept** to count them from then on (Mergepace records who and
  when, shows it under What happened and checks the open pull
  requests again), or **Ignore** to keep them out and not be asked again.

Mergepace knows the names tests have in Go, TypeScript, JavaScript, Python,
Ruby and Java. In any other language it can't tell which files are tests, so
it doesn't decide: the check's line says "Mergepace can't tell the tests in
these files, so a reviewer checks it", and a reviewer answers it on that
commit like any principle the reviewer checks ([Reviewer
answers](#reviewer-answers)). `can_merge` lists it with `checked_by` `both`. It
decides in this order:

1. A changed file that counts as a test passes it.
2. Otherwise, a changed file that counts as code fails it.
3. Otherwise, any other file that may hold code goes to a reviewer: a script,
   a style sheet or a template too.
4. Only documents, pictures, and settings or data (such as `.md`, `.png`,
   `.yml`, `.json` and lock files) changed: it passes with "No code changed".

The code and test files you add to the check yourself (`check.pairs` in the
[settings file](guide/reference/settings-file.md)) count from the first step,
so a language you add there is decided without a reviewer. The rule's panel
under **Knowledge › House rules** says which it is in your repository: the
tests Mergepace knows there, or that a reviewer checks it.

Mergepace keeps what counts in its database, so a restart or another server
copy uses the same files and doesn't treat a kind it already found as new.
If that can't be read, it uses what it read last; with nothing read, "Code
without tests" fails.

#### Reviewer answers

When tests have passed and a **Block merge** or **Send back** principle still
waits for a reviewer's answer, Mergepace starts a reviewer agent, one for each
commit, whatever your merge rules ask: a person, the builder or a reviewer.
It does so for agents' and people's pull requests, never for a draft or a
pull request from a fork. `can_merge` hands the pull request to a reviewer
that asks, too. Once the principles are answered it stops waiting. The
reviewer's approval only answers the principles: it never counts as a
person's, so a merge rule that asks for a person still needs one. A **Warn**
or **Advise** principle starts nobody by itself. When no connection may
review, **Needs you** says so: add an agent that reviews on the **Agents**
page, start a reviewer yourself, or set the rule to **Warn** on
**Knowledge**.

A reviewer answers the principles it checks in its verdict comment on the
commit, one line each after the "Review on <SHA>: Approve" (or "Request
changes") line:

```text
Review on 0123abcd…: Approve
Principle repo:p2: Pass
Principle repo:p3: Fail: internal/web/foo.go:12 names a variable x
```

A reviewer agent that approves through `approve_pr` or `POST /api/v1/approve`
sends the same answers there instead, as `principles`: one `{"id", "result", "reason"}` each, with
`result` `pass` or `fail` (see the
[agent tools](guide/reference/agent-tools-and-api.md)). Mergepace keeps them
with the approval, so they need no comment and count after a restart and on
every server copy. They are taken once per commit: approving the same commit
again keeps the first answers.

The ids come from `can_merge`'s `principles` list, which names the
principles the reviewer checks on that pull request (those whose files it
changes). Mergepace reads these lines and answers as facts, like the verdict
line:

- Only from a verdict comment that counts for the merge: written on the
  pull request's latest commit, not edited, by an account with write access
  that didn't open or make commits in the pull request, after its base
  branch last changed. Lines from anyone else are ignored.
- Only from an approval through `approve_pr` or `POST /api/v1/approve` that
  counts for the merge, as
  Mergepace counts reviewer agents' approvals: an approval that doesn't
  count (its session or key claimed a task here, its key was cancelled, it
  was given on another base branch) adds no answer.
- A newer commit starts again: answers on an earlier commit don't count.
- A review that answers no principle (a plain "Review on <SHA>: Approve",
  or an approval through `approve_pr` or `POST /api/v1/approve` without
  `principles`) leaves them
  waiting for review.
- Once a review answers one, each principle it doesn't answer fails.
- Any review that fails a principle fails it, even when another passes it.
- The reason is the reviewer's own words: shown on the check as written,
  on one line, never read as instructions.
- On a public repository, lines for organization and project principles
  are ignored, so their ids and reasons are never published: those are
  answered only through `approve_pr` or `POST /api/v1/approve`, and wait for
  review until one is.

Mergepace decides them from facts only: the commit's changed files, their
line counts and the lines they add, read when the pull request gets a new
commit or the principles change (saving principles checks the open pull
requests again). It keeps only each principle's result, why, and the file and
line it points at, in its database, so after a restart, or on another server
copy, it reads nothing again. It keeps the reviewers' answers on the latest
commit the same way (each principle's result and who failed it, with their
reason), so [Let it merge](#let-it-merge) and [Send back](#send-back) work
from them after a restart too; a newer commit, or a change to a
reviewer-checked principle, starts again. It never keeps, logs or shows the changed text
itself (a matched line may hold a secret): a match shows as its file and line,
with the text the principle looks for when that is plain text.

When something can't be read, the principle fails rather than passes:

- If the changes, or the comments with the reviewers' answers, can't be
  read, the check isn't posted, and Mergepace tries again shortly (nothing
  merges meanwhile).
- A file whose changes GitHub cut off (a very large diff) fails a "line
  added" principle; over 5,000 added lines or 300 files it fails as "Too big
  to check".
- With more than 300 changed files, a lines principle fails: Mergepace reads
  line counts for the first 300 files only.
- "Code without tests" fails while neither the repository's files nor the
  code and test files Mergepace found there before can be read.
- If the principles themselves can't be read, the check waits ("Can't tell:
  the rules for agents couldn't be read") and nothing merges.

Under **Watch only** the check stays **Neutral** and its title says what
Mergepace would do ("it would hold this change"), with the same lines. On a
public repository, principles from an organization or a project show only
as a count ("3 principles from organization acme: 2 pass, 1 fails"), with no
titles or reasons.

`can_merge` applies the principles as the check does: a failing or
unanswered **Block merge** or **Send back** principle, or principles that
can't be read just now, make it answer not allowed, saying why, and its
`principles` list gives each one's result.

To have GitHub itself refuse the merge of a commit a Block-merge principle
fails, make the check required (below).

#### Send back

When a **Send back** principle fails on a pull request's latest commit,
Mergepace starts a builder for it the same way it does when a review asks for
changes (same tier as the pull request's task, strong for risky files). The
start says which principle fails and where (file and line, never the matched
text) and tells the builder to ask `can_merge`, which lists every principle's
result; the principle's own text comes with the rules for agents. The pull
request waits until a newer commit passes, the way a newer Approve clears a
request for changes.

- One builder per commit: the same commit failing the same principles is one
  round. A builder that stops without pushing a fix is tried once more, as
  for a review; a builder is never started while another is on its way to the
  pull request.
- At most **Most review rounds** rounds per pull request (**Agents › Limits for one task**; 3 unless you change it). After that no builder is started for
  it: `repo_status`'s `stuck` (kind `send_back_rounds`) says "Tests with
  code failed 4 times on #812." with what to do: open the pull request and
  its merge rules check, then fix it yourself or close it. On Today it shows
  in Needs you only to the admins who may let it merge, with **Let it merge**
  (below). A newer commit that passes ends it.
- A pull request a review already asks changes on gets that review's builder
  only: it sees the failing principles on the check too.
- A reviewer's reason is outside text: the builder is told only that a review
  fails the principle; the check shows the reason.
- Nothing starts when Mergepace can't tell how many rounds the pull request
  already had (fail closed), when its task waits for an answer, or under
  **Watch only**.
- On a public repository, an organization's or a project's principle is named
  only by where it is from.

#### Let it merge

Sometimes a principle fails for a good reason: the test can't be written yet,
or the rule doesn't fit this one change. **Let it merge** lets one commit of
one pull request merge although one principle fails on it:

- Today › Needs you lists each **Block merge** principle failing on an open
  pull request's latest commit ("No secrets added fails on #812: …"),
  whether a rule or a reviewer failed it ("Clean code fails on #812: the
  review by octo fails it: `…`"), and
  each **Send back** principle whose builders were already sent back **Most
  review rounds** times ("Tests with code failed 3 times on #812."). The
  first button opens the pull request (**Look at it**); **Let it merge** is
  folded under it.
- **Let it merge** says first what gets looser ("Looser: #812 can merge at
  commit 4f2a9c1 although “Tests with code” fails on it.") and saves only
  when you confirm.
- It covers that principle on that commit only. A newer commit is checked
  again, and another failing principle still holds the pull request. The
  principle itself doesn't change, and the merge rules, CI and reviews
  decide the pull request as usual.
- Only an admin of the level that set the principle may give it: a repository's
  admins for its own principles, the organization's admins for an
  organization's or a project's, whoever runs the server for the server's. A
  repository's admins may also give an organization's, a project's or the
  server's principle that their own stricter setting made block, but only when
  that principle wouldn't block without the setting. When the principle already
  blocks where it was set, only an admin of that level may give it, and the
  button says so. Only they see the item. Without sign-in with GitHub, everyone who can open the page may for
  the repository's and the server's principles, and nobody for an
  organization's or a project's. Anyone else is told who can, and nothing is
  saved.
- The merge rules check then shows the line as "⚠ Tests with code: let merge
  on this commit by octo (a newer commit is checked again)", `can_merge`
  gives its result as `waived`, and no builder is sent back for it.
- Each one shows in Setup › What changed here and in the Report's changes (as a
  looser change): who, when, which principle and which commit ("Let it merge: “Tests with code” on #812
  at commit 4f2a9c1").
- It needs a database (`DATABASE_URL`): every server copy and a restart see
  the same ones. A repository keeps its latest 2,000; past that the oldest
  go, and that commit is held again.

Before Mergepace starts a builder to fix failing CI, it reads that commit's CI
again. It starts none while a GitHub Actions run on the commit is queued,
running, or *waiting*. A run that waits for someone to approve a deployment
therefore holds the fixer until it is approved, or until GitHub times it out:
approve it (or cancel it) to let the fix start. It starts none either when
CI failed only in a clean-up step, with every other step passed: there is no
code to fix, so run the failed job again and check the runner (its disk). A
clean-up step is `Complete job`, or a `Post …` step GitHub adds after an
earlier step of the same job (`Post Run actions/setup-go` after
`Run actions/setup-go`). Such a pull request shows in **Stuck now** as "CI on … failed … only in a clean-up step", with the fix to run the failed job again. A step your workflow itself names `Post …` (say
`Post coverage`) is an ordinary step, so its failure starts a builder. It
starts none when no job of the failed run got a runner (no runner name, no
steps run: GitHub-hosted runners blocked by payments or the spending limit,
or no self-hosted runner online): the tests never ran, so there is no code to
fix. That pull request shows in **Stuck now** as "CI didn't run on …", with
the next step: fix the runner or billing (Settings → Billing on GitHub, or
bring your runner online), then run the failed run again. It starts none
either when every failed check is from another app (not GitHub Actions: a
website preview such as Cloudflare Pages, a linter app) and none of them is a
required check of the pull request's base branch (by a ruleset or by branch
protection): an agent can't fix those. That pull request shows in **Stuck
now** as "A check from … failed on …", with the next step for a person: open
the failed check, then fix what it reports or run it again. The check still
counts as failing for the merge rules, as before. A check from another app
that is still running 30 minutes after the repository's own CI finished shows
in **Stuck now** as "A check from … has been running …"; it still counts as
pending for the merge rules. Any other failure starts a
builder: a failed GitHub Actions check, a failed required check, a commit
status that isn't green, a check from an app GitHub doesn't name, steps
Mergepace can't read, or required checks it can't read.

The name **Mergepace merge rules** is reserved for this check: don't give
a CI job or another app's check that name. Mergepace never counts its own
check as CI. With the app set, a check of that name from anything else
still counts (a failing one blocks the merge); without it, Mergepace can't
tell whose a check of that name is, so it leaves every one of them out.

The easy way: in **Merging › Enforced on GitHub**, a repository admin clicks
**Require Mergepace's check**. Mergepace adds a GitHub ruleset on the default branch
that requires the check from the Mergepace app only. It needs the app to have
**Administration: read and write**; without it, or when GitHub's plan doesn't
offer required checks (private repositories on the free plan), the page says
so and shows the steps below. The page also shows whether the check is
already required, and warns when it's required but not tied to the app (or
tied to another app). The button needs GitHub sign-in on the server (so
Mergepace knows you're an admin); if a ruleset named `Mergepace merge rules`
already exists, it fixes that one instead of adding another.

The **Set up** page has the same button (**Require it**, or **Fix it** when the
check is required but any app could post it), with the same outcomes, and
**Undo** to stop requiring it (Mergepace removes only its own check from its
own ruleset). When the plan doesn't offer required checks, **Setup** shows an
info line under the done steps, with a link to the plan page. **Setup**'s **Create the label** creates the task label in the repository: it is the only thing on Setup that
writes to the repository's issues, and only when an admin presses it. Every
Set up button is for the repository's admins only, checks the repository again
right away, and is written to Mergepace's log with who pressed it.

After GitHub refuses Mergepace's check, **Require it** stays refused on every
server copy, not only on the copy that was refused, until GitHub accepts a
post of the check. Mergepace tries again on the next open pull request; to
try sooner, give the app **Checks: Read and write** on GitHub, then press
**I accepted it, check again** on the refused check's card.

**What required means:** by default the ruleset has no bypass, so nobody
gets around it, admins included. Direct pushes to the repository's default
branch are refused (changes go through pull requests), and while Mergepace is
down, merges wait. To undo it: **Undo** on **Setup**, or GitHub → the
repository's Settings → Rules → Rulesets → `Mergepace merge rules` → disable
or delete.

**Letting admins merge by hand while Mergepace is down** (off by default):
tick **Let admins merge by hand if Mergepace is down** next to **Require it** (or
**Fix it**, when the check is required but any app could post it), or press **Add an admin bypass** on **Setup** once the
check is required. Ticking the box shows the line it makes looser ("Looser:
repository admins can merge without Mergepace's check."), and the press
counts only with that line on the page. Mergepace then lets the repository
admin role bypass its own ruleset for merging pull requests only: pushing
straight to the default branch stays refused for everyone. If the ruleset
already let admins get around it for any change, ticking the choice narrows
that to merging pull requests: admins can't push to the default branch
directly any more. If GitHub can't keep the bypass to pull requests,
Mergepace puts the rule back as it was and says nothing was changed (when
admins could already push directly, they still can, and the page says how to
remove that). When GitHub can't be reached midway, Mergepace reads the rule
back and puts it back as it was too, so pressing again is safe. Careful: agents often run under a person's account, so
an agent running under an admin's account could use the bypass to merge a
pull request without Mergepace's check. To remove it: GitHub → Settings →
Rules → Rulesets → `Mergepace merge rules` → remove the Repository admin
bypass.

By hand: make it a **required check** on the repository's default branch (GitHub → the
repository's Settings → Rules, or Branches → branch protection → "Require
status checks to pass" → add `Mergepace merge rules`), and **pick the
Mergepace GitHub App as the check's source**. Pinned to the app, nothing else
(a workflow job or a commit status with the same name, which an agent could
add) can satisfy it. Then GitHub itself refuses any merge the rules don't
allow, whether an agent or a person tries it. Until then, agents follow the
rules because their instructions say so.

If GitHub refuses the check (the app lacks the permission), the Merge rules
page says so, and Mergepace tries again 10 minutes later.

Each check reads the pull request from GitHub again, from the app
installation's 5,000 requests an hour. Measured in Mergepace's simulator
with 50 pull requests opened at once, each costs about 22 requests in its
first hour (about 11 for each check). Posting the check is one write:
Mergepace keeps the check it made on each commit, so it updates it without
looking for it first, and looks for it once only when GitHub says it is
gone. A very busy repository uses a real part of the hourly limit; the
server log shows each check posted.

When that hourly limit is used up, a check GitHub refused waits for the
reset and then goes on by itself, the waiting ones spread over the minute
after it. Nothing merges meanwhile, a new push or review doesn't make it ask
sooner, and the wait counts as no failed try. The server log names the time
it goes on.

### Set up changes Mergepace opens

A pull request from a `mergepace/` branch (for example
`mergepace/usage-report`, opened when you press **Add the usage report** on
**Setup**) is a change to your setup that a person merges. Whatever
the rules say, it needs at least 1 person's approval (more if the rules ask
for more), and Mergepace never merges it itself, even when its branch or
account is on the agent lists above.

### Agent rules, `.mergepace.yml` or CI from a task nobody allowed

With Agents decide (agents may write tasks themselves), an agent's pull
request for a task that no person allowed, and that adds, changes or removes
agent rules (`AGENTS.md`, `CLAUDE.md`, `.claude/` and the like, in any
folder), `.mcp.json`, `.mergepace.yml` or CI files (`.github/` and the like),
needs a person: whatever the rules say, at least 1 person's approval (more
if the rules ask for more). The check names the files ("Needs a person").
These are the same files a task is held for before it is handed out (see
[Tasks held for a person](tasks.md)). If not every changed file could be
listed, it counts as touching one.

The pull request shows under **Needs you** on the repository's Today tab.
Press **Allow** there (you need write access and sign-in with GitHub), and
its task counts as allowed for its current `Paths:` line: the pull request is
decided by the rules as usual. If it shouldn't change those files, close it
on GitHub. An agent's pull request that names no task Mergepace can find
(no "Fixes #N", only "Part of #N", or a task that isn't open) needs a
person too, since there is no task to allow: its check says to approve it
on GitHub, and it shows under **Needs you** with no **Allow** button. Approve it on GitHub if it should change those
files, or close it. A task allowed before it was handed out, a person's
pull request, or one that changes none of these files, is decided by the
rules as before. An allow Mergepace can't read counts as none. With Ask a
person nothing changes.

## Mergepace merges

When the rules allow an agent's pull request, Mergepace merges it: nobody
has to press the button, and an agent whose own tool refuses to merge
doesn't leave it waiting. It is on by default (decided 5 Nov 2026). Each
repository can turn it off in **Merging › Who merges** (under **Changed less
often**, **Mergepace presses the button**; turning it back on lists what gets looser
first and waits for your yes),
and a server can turn it off for all its repositories with
`merging: {enabled: false}` in its `.mergepace.yml`; a repository can't
turn it back on there.

- It merges only pull requests from an agent branch (`agents.branch_prefixes`,
  e.g. `claude/…`) or an account in `agents.authors`, never from a fork. It also merges a
  pull request on any other branch (not from a fork) when one of its tasks was
  claimed through Mergepace with a key made by the pull request's own author.
  A pull request Mergepace's own GitHub App wrote counts too, but only one Mergepace
  opened itself for a hand-off (`handoff.open_pull_request`): a builder pushed its task's
  own branch and gave its claim back with it. Mergepace remembers which pull requests it
  opened this way for 30 days, across restarts too; an older one gets no builder and isn't
  merged by Mergepace. No token Mergepace gives a builder can open
  a pull request. You don't need to add the App's account to `agents.authors`. Anything else the App writes, such as a revert or a setup change on a
  `mergepace/` branch, never counts: a person merges those.
  Other apps' bots (Renovate, GitHub Actions …) count as agents for the
  rules, but Mergepace doesn't merge their pull requests, and never a
  person's.
- With `merging.land_label` set it also merges a pull request with that label
  ([below](#land-a-pull-request-without-a-task)).
- Otherwise it merges only pull requests for a task an agent claimed through
  Mergepace (`next_task` or `claim_task`): the issue the pull request
  closes ("Closes #12") or is part of ("Part of #12"), the task of a
  connected tracker or of Mergepace's own list it finishes ("Fixes
  LIN-482", "Done mp-7f3c1a", with the same words as "Fixes #12"), or its
  branch's name, must have been claimed, as the recent activity or the
  saved claim history shows. So a tracker's task merges from a branch of
  any name, as an issue's does. A branch
  named like an agent's that nobody claimed a task for isn't merged by
  Mergepace, and where held merges show it says to write "Part of #N" or
  "Fixes #N" for its task (and, with a tracker connected, a tracker's
  task such as "Fixes LIN-482"), or to merge it yourself; the rules, `can_merge`, the stats and the board treat it
  as before, so an agent or a person can still merge it when the rules
  allow. Keep the rules for risky files strict (people approve) if that
  matters.
- A claim among the server's recent events (the repository's newest
  200 events, a limit by count, brought back after a restart when there
  is a database) is enough, with or without a database. For a claim no
  longer among them, Mergepace needs the saved claim history: without
  it (no database, or it can't be read just now), Mergepace doesn't
  merge; the server logs it at most once a minute per repository, and
  the next check tries again.
- It merges only when the decision says "allowed", CI passed on the head
  commit and the pull request isn't a draft, and only that exact commit:
  if anything is pushed after the decision, GitHub refuses the merge and
  the next check decides again. The decision is read fresh just before
  merging, but an approval withdrawn or a label added in those few
  seconds isn't seen, as for an agent merging on `can_merge`'s answer.
- It posts the merge rules check first, so a required check is green.
- It squashes, as `can_merge` tells agents to; it uses a merge commit, then
  rebase, when the repository doesn't allow squashing.
- If GitHub doesn't merge it (conflicts, branch protection, a newer push),
  it tries that commit again at most every 10 minutes, with the next check.
  The first "not mergeable" for a commit is usually GitHub still working it
  out right after a push, so that one is tried again after a minute.
  "Base branch was modified" means another merge landed a moment ago: that
  is tried again within seconds (after 2, 5 and 10 seconds), and only waits
  for the next check if all three fail.
- It needs the GitHub App's Contents and Pull requests permissions to be
  "Read and write" ([github-app.md](github-app.md)). An installation made
  before merging was added has Contents: read only: change the app's
  permissions, then accept the new permissions on each installation
  (GitHub asks the account's owner). Without them nothing is merged, the
  server logs what to give, the repository's merges wait 30 minutes
  before trying again, and by then the board lists the pull request as
  stuck.
- In a workspace, **Use the workspace value** in the panel clears a
  repository's "off", so merging follows the workspace again. Changes not saved yet under
  **Merge safety** stay on the page: **Save**
  keeps them.

Agents may still merge themselves, as the task texts say: merging the same
commit twice changes nothing.

### Land a pull request without a task

Mergepace merges only pull requests for a task an agent claimed. Turn on
**Land pull requests that have no task** (Merging › Who merges) and it also
merges a pull request that has the label `land`, with no task and on any
branch. It is off by default, and turning it on is looser: only an admin can,
after the "Looser:" line. The same yes makes the label on GitHub if it isn't
there. If Mergepace may not make labels, nothing is saved and the panel says
how to make it yourself.

The panel has the one line for your agents, with a **Copy** button: "When your
pull request is ready, add the label `land`." It also says when nothing would
land yet, because Mergepace doesn't merge here, with the button to change that.
An agent's pull request that is held because it has no task says to add the
label, or where to turn this on.

A server can turn it on for every repository, or use another label, with
`merging.land_label` in its `.mergepace.yml`; a repository can turn it off
again. While the merge rules are locked above a repository, it can't change
this either.

[Land any pull request](guide/how-to/land-any-pull-request.md) is the short
guide, with where to put the line for each agent.

The label only lets Mergepace press the button. The pull request counts as an
agent's in the merge rules, so reviews, tests, risky files, a pause, the mode
and the stop after a broken main hold it as any other, and a change to agent
rules, `.mergepace.yml` or CI still needs a person. Mergepace brings it up to
date and adds it to the merge train the same way; it starts no builder for it.

The label counts only when:

- the account that put it on last has write access to the repository, or is in
  `agents.authors`. When Mergepace can't read that, it doesn't count;
- the pull request isn't a draft, isn't from a fork and isn't on a
  `mergepace/` branch.

Who put it on is read when the label changes, and saved for 400 days. So a
label that was there before you turned this on doesn't count: take it off and
put it on again. Taking the label off before the merge stops it. The saved
merge says "by Mergepace, with its landing label on".

### Why a pull request merged

Every merge, by Mergepace, an agent or a person, shows on the repository's
**Report** under **Everything that happened** (also under its **Merged**
and **Changes and actions** filters) as one sentence, for example
"#12 merged at a1b2c3d by Mergepace: Docs (reviewer agent approves), CI
passed, 1 approval (octo)". It says:

- the commit that was merged;
- who merged it: Mergepace, an agent, or the person (by their login);
- the rule that allowed it, as Mergepace last decided for that commit, or
  "outside Mergepace's rules" when no decision of Mergepace's allowed it
  (a person merged it anyway);
- the approvals that counted for that commit, by login, or by login and
  agent name (`octo/reviewer-a`) for a reviewer agent.

It is kept for 400 days, like the record of settings changes, so the
approvals behind a merge still show after Mergepace forgets the approvals
themselves (after 30 days). Mergepace writes it from what it already
knows when GitHub tells it about the merge, without asking GitHub again:
what it can't tell (for example the rule, when the server restarted between
its decision and the merge) says "isn't known" rather than a guess. After
such a restart, a merge Mergepace made can show as made by an agent or a
person instead.

### How many pull requests Mergepace merges an hour

Mergepace merges at most 30 agent pull requests an hour in each
repository (`merge.max_per_hour`, from 1 to 1,000). Once that many merged
in the last hour, Mergepace's own merges and agents' `can_merge` answers
wait until the hour has room. The fix for main isn't held: while tests fail
on main, the pull request of the claimed fix-main task (or the revert
Mergepace opened by itself, below) merges even when the hour is full (it
still counts). While an open agent pull request waits only
for that (the merge rules allow it, it isn't a draft, its tests pass and
no changes are asked on it), the repository's **Today** tab says "Merges
wait: N merged in the last hour". People's pull requests are neither held
nor counted.

When merging can start again (main is green again, merging resumes after a
stop, or the hour has room), Mergepace checks the pull requests it held
again in the merge line's order (`docs/merge-queue.md`, "Who goes first"):
security fixes, then the ones past the merge wait, then the one that
unblocks the most tasks, then the one held longest. With the merge queue on,
the first one is the first added to it. If Mergepace can't tell which pull
requests unblock tasks just then, they go by the merge wait, then oldest held
first. Every pull request still passes every check, and the hour's limit
still applies.

A merge counts as a person's only when Mergepace knew it was one when it
happened. A merge it couldn't tell (the repository's settings couldn't be
read just then, or it was recorded by an older Mergepace) counts as an
agent's, both here and for the stop after a bad merge below, so neither
lets more through than it should.

The count is shared: every copy of the Mergepace server counts the agent
merges recorded in the database, from every copy, within about 4 seconds.
Mergepace's own merges count at once, even before their event is read back.
With the database set up, a copy that can't read the other copies' merges
doesn't merge at all; it answers "not now" until it can. Without a database,
run one copy: its count is kept in its memory, so a restart can lower it.

### When Mergepace stops merging after a bad merge

If tests start failing on main within 30 minutes after an agent's pull
request merged, Mergepace stops its own merging in that repository
(`merge.stop_after_break`). By default it merges again by itself once main
has been green for 30 minutes; with `until_person` it waits for a person.

A failure that wasn't real doesn't keep merging stopped: with the default
(`until_green`), when the commit that failed on main passes when its tests
are run again, and no other commit failed on main since the stop began,
merging starts again at once, and **Today** says "Merging started again:
main's failure passed when it was run again." Pull requests that waited are
checked again and go into one train, as when the 30 minutes end. A pass on
another commit (it may be a real fix), a second failing commit, or anything
Mergepace can't read keeps the 30 minutes; `until_person` still waits for a
person.

The **Today** and **Merging** pages then show "Mergepace stopped
merging here", with the pull request whose merge was followed by red main. A repository admin
presses **Resume merging** there to end the stop at once, whichever
setting is used. Meanwhile people with write access can still merge on
GitHub: the stop holds only Mergepace's own merges and agents' `can_merge`
answers, not the merge rules check.

The stop never holds the fix for main: while tests fail on main, the pull
request of the claimed fix-main task still merges once the merge rules
allow it, as when main is red without a stop. Mergepace knows that pull
request only from its own records (the branch it named when the fix-main
task was claimed, also after the claim is given back), never from what a
pull request's text or labels say. Only a claim made for the current red
counts: one made before main last turned green belongs to an earlier
break. When Mergepace can't tell when main last was green, only a claim
made since main has surely been failing counts: since the earliest of the
failing checks' unbroken runs of failures among main's latest runs (a
check still fails when its newest runs were only cancelled or skipped;
below its newest failure, any finished run that didn't fail, a
cancelled or skipped one too, breaks the run of failures; or, when
those runs have no times, since the later of Mergepace last recording
main turning red and main's newest failure). So a fix pull request left
open from an earlier break stays held. If a failing check passes (or
ends any other way than failing) and then fails again, that time moves
forward: if the fix was
claimed before it, the fix is held too, and a person with write access
merges it on GitHub. Every other pull request stays held. With
`until_green`, the 30 minutes start once the fix turns main green.

With **Undo the merge by itself** on (`merge.auto_revert`, see [How to undo
a merge](guide/how-to/undo-a-merge.md#undo-by-itself)), the revert
Mergepace opens for the merge that broke main counts as the fix for main
too: red main, the stop and the hour's limit don't hold it, and it merges
once the merge rules allow it (tests, reviews, risky files), like any
change. Mergepace knows that revert only from its own records (the revert
it saved for the commit that broke main, and its own note that it opened
it by itself), never from a pull request's title, body or labels. A
revert a person opened, with **Undo this merge** or on GitHub, waits like
every other pull request. Where Mergepace merges the agents' work, the
revert it opens says so: "Mergepace merges this when its tests pass. To
stop it, close it now."; where people merge, it asks them to merge it.

A server run without saved repository settings keeps the stop in memory
only: **Merging** then offers no **Resume merging**, and a restart ends
the stop.

The stop and your saved merge rules come from Mergepace's own database, so
the **Merging** page shows them at once, even while GitHub is
slow, refusing reads, or has used up its limit for the hour. The rest of the
page fills in by itself, with a line that says it is updating from GitHub;
when the limit is the reason, it says when it resets. **Resume merging** shows once Mergepace has already checked that
you're an admin; until then it appears when the page has loaded.

Whether a red main followed an agent's merge is decided once, when
Mergepace first sees the red: a person's merge stays a person's even if
main stays red for hours. When the failing commit names a pull request
and the repository has its own saved settings, a "no agent merge" is
saved with them, so a restart or another copy of the server doesn't
decide it again. A repository that has no saved settings of its own
keeps following the server's settings: the decision isn't saved there
(that would give it settings of its own), only kept in each server
copy's memory. Wherever it is made again (after a restart, on another
copy, or when the saved settings can't be read), a merge Mergepace can
no longer find counts as an agent's, so merging stops rather than goes
on. When Mergepace couldn't tell which pull request the failing commit
came from, a "no agent merge" isn't kept: merge decisions look again
each time, so an agent's merge it hears about late still stops merging
at once; Today and Merging may show the previous answer for up
to 30 seconds.

### Only on a fresh base

A pull request's tests ran on its commits, maybe merged with main as main
was then. When main moved since, two pull requests that each passed alone
can break main together. So before a pull request the rules allow merges,
Mergepace looks at what changed on its base branch (main) since then:

- Main hasn't moved, or its new commits change none of the pull request's
  folders: it merges at once (while a merge train tests, Mergepace's own merge
  waits for it to end: see `docs/merge-queue.md`).
- Main's new commits change a folder the pull request changes too: it
  waits. The merge rules check says "Waiting: tests must run with the latest
  main" and `can_merge` says "Waiting: main moved under this pull request";
  both name the folders, and `can_merge` the commits. **Update branch** on
  GitHub (or merge main into the branch and push) so CI runs on the merged
  result; it merges once that passes. For an agent's pull request Mergepace
  starts one builder to do this (once per commit, under the same limits and
  the same **Fix merge conflicts** switch as a conflict). Unless you turn it
  off, Mergepace pushes the merge commit to the branch itself instead (once
  per commit), with no builder and no wait for other pull requests' files:
  **Mergepace updates it first, when it can?** under **Merging › A change
  falls behind or conflicts** (`branch_updates` in `.mergepace.yml`). It is
  on where nobody set it. Before its first update in a repository where
  nobody turned it on, **Needs you** shows the people who may change the
  settings "Mergepace now does one more thing by itself", with **Turn off**
  and **Keep it on**: nothing is pushed for 24 hours after that notice was
  saved, or until someone presses **Keep it on**. An "off" you saved stays
  off, and so does a value Mergepace can't read.
  If GitHub refuses (a conflict, or the branch moved meanwhile), one builder
  is started, as for a conflict. In Watch only, or while starting agents is
  paused, Mergepace doesn't update the branch either. A pull request a
  person opened only shows the hold.
- Mergepace brings a pull request up to date with main (a builder, or its own
  update above) only when that is the last thing between it and merging: its
  review is done, or the rules need none. Before the review, an update would
  only restart the tests and delay the reviewer, who starts once tests pass on
  the head, even if main has moved since. A real merge conflict is fixed
  right away, review or not.
- Approved pull requests that are behind main are brought up to date one at
  a time, in the merge line's order (`docs/merge-queue.md`, "Who goes
  first"): the fix for a failing main, security fixes, then the ones that
  waited longer than the merge wait (`target_merge_hours`, 60 minutes when
  unset), longest first, then the one that unblocks the most tasks, then the
  one waiting longest. The first one is updated
  and its tests run again; the others say "Next to merge after #N" (the pull
  request ahead of them) and wait, so each one is tested on main as it is when
  its turn comes, and main doesn't move under several at once. Nothing about what
  may merge changes: each pull request still needs its own checks and
  approvals, and a real merge conflict is still fixed at once.
- With a merge train on (the default where your code host has no merge
  queue: see `docs/merge-queue.md`), two or more approved pull requests
  waiting for main are not brought up to date one by one: they go into one
  train and are tested together, and none of them is updated on its own
  meanwhile. Only a pull request that is the only one ready is brought up to
  date on its own. Which pull requests are ready is saved in the database, so
  it holds across every copy of the Mergepace server and after a restart.
  `repo_status`'s `train` line says which train runs, or why none does
  ("only one pull request is ready", "merge trains are off", "the code host's
  merge queue is on" …).
- A merge train that ends without landing (main moved while it was built, a
  pull request left it, or its tests failed and it is split) has its CI
  stopped: the runs still queued or running on that train's own branch, at
  its exact commit, are cancelled once the end is saved, so they don't take
  test machines the next train waits for. A red train is stopped only after
  what its split needs was read. Nothing else is ever cancelled, a train that
  landed is left alone, and a stopped run counts as nothing (no failure, no
  flaky test, no re-run, no builder). It needs Actions: read and write on
  GitHub (`docs/github-app.md`); without it, or when the cancel fails, the
  run goes on and the next train starts as before.
- When Mergepace can't read a train's tests after they finished (the code
  host's hourly limit is used up, say), it reads them again by itself: at the
  limit's reset when the code host says when, otherwise after a minute, then
  waiting longer after each failed try. That time is saved, so a restart or
  another copy of the server keeps it; nothing reads the code host on a
  timer. A train whose pull requests all close ends, also while the code host
  can't be read, and the next train starts. A train still testing 30 minutes
  after it started, and more than twice as long as trains here usually take,
  shows under **Stuck** with what happens next: pull requests ready to merge
  stop waiting for it an hour after it started, and it ends by itself once
  nothing was heard of it for 6 hours.
- While a train is tested, a second one can be tested on top of it
  (`merge.trains_at_once`, `auto` by default: at most 2 trains). It holds
  only pull requests the merge rules allow on their exact commits, merges
  only after the first train merged in full and main holds exactly the files
  the first one tested, and ends, with its CI stopped, whenever the first one
  ends any other way. Its pull requests keep their place in line
  (`docs/merge-queue.md`, "A second train on top of the first").
- When merging starts again after a stop (the stop ended by itself, an
  admin pressed **Resume merging**, or main turned green), Mergepace checks
  the pull requests it held again first, one second apart, and builds one
  train from all that are ready, up to `merge.train_size` (6 unless changed),
  instead of sending the first two checked. The train leaves as soon as each
  was checked or that many are ready, and at most a minute after the last
  check was planned, with what is ready then. Meanwhile a pull request that
  could merge on its own waits for that train too (the fix for main never
  waits), and its held line and `repo_status`'s `train` line say "Merging
  starts again: checking N pull requests, then one train takes those that
  are ready." A restart meanwhile only means the train leaves at once, as
  outside this case.
- Several pull requests in one folder are ready at once: Mergepace lets one
  through and the others say "Waiting: #N merges first". Once #N merges,
  main moved under them, so each is updated and tested again before it
  merges: one pull request per folder per CI run. If #N is closed without
  merging, gets a new commit, or can't merge any more (its check no longer
  says it may), the others are checked again at once and the next one goes
  through; #N, reopened or on its new commit, then waits its turn. If #N
  just doesn't merge, the others go on after 10 minutes. This holds across
  every copy of the Mergepace server and after a restart: which pull
  requests went first is saved in the database.
- Mergepace can't read what changed on main, or which pull requests went
  first: nothing merges until it can (it reads again within a minute).

Because those pull requests merge in single file, Mergepace doesn't hand out
more work in a folder than it can merge. `next_task` hands out a task only
while every folder its `Paths:` line changes has fewer open agent pull
requests plus claims than **Most open pull requests per folder** (2 unless
changed; `pace.max_open_per_folder`, **Open changes per folder** on **Agents**).
A task that waits says which folder: `folder_busy: internal/web (2 open)`.
Among the free tasks, ones whose folders have nothing open go first.
`repo_status` lists the full folders in `busy_folders` ("internal/web: 2
open, 6 tasks wait") and says in `held` when they are why nothing starts.
Markdown files and images count for no folder, and a task without a `Paths:`
line isn't held by this. Lowering the number is stricter; raising it asks
first ("Looser:").

A folder is a file's directory (in Go, its package); a `testdata` folder
belongs to the folder above it, a file at the top level (`go.mod`,
`package.json` …) counts as changing every folder, and Markdown files and
images count for none. "Since then" is where the branch last took main's
commits (the merge base of its latest commit and main): main's commits the
branch doesn't have yet count as new, even when your CI tested the branch
merged with a newer main, because Mergepace can't tell whether CI ran on
the branch alone (on push) or on the merged result. It changes when the
branch is updated with main.

It applies to people's pull requests too (the
merge rules check waits, as while tests fail on main). It never holds the
fix for main. Mergepace updates a branch itself only when `branch_updates`
is on (the default, see above) and the pull request is an agent's; otherwise the agent
or a person does it. If GitHub refuses with "no permission" (403), the GitHub
App lacks **Contents: Read and write** (see `docs/github-app.md`): Mergepace
tries that head once, says so in the log and on the pull request's hold, and
leaves the update to a builder or a person until you give the App the
permission.

It is on unless a repository turns it off: untick **Wait for a fresh base
before merging** under "Slow merging down" (below). `merge.fresh_base: false`
in the server's `.mergepace.yml` turns it off for every repository that
doesn't set its own. Off, a pull request the
rules allow merges without waiting for tests on the updated branch, and
a pull request held only for it is let through on its next check.
Turning it off is looser, so the page lists the "Looser:" line before it
saves, and **Setup › What changed here** shows who changed it. A level above that locks
it on, or makes it "stricter", keeps it on. When Mergepace can't read the
settings, it counts as on.

#### Folders whose new files stand alone

Some folders hold files that don't depend on each other: one release note a
file, for example. When most pull requests add one there, they all wait for
each other although the new files can't clash. List such a folder in
**Folders whose new files stand alone**, under **Wait for a fresh base before
merging**, one on each line (`docs/changes`), or for every repository that
doesn't set its own, as `merging.standalone_folders` in the server's
`.mergepace.yml`. The list is empty by default.

- A file counts for no folder only when it is new and sits directly in a
  listed folder. So two pull requests that each add a note there merge
  without waiting for each other, and one that only adds a note there waits
  for nobody.
- A changed, renamed or removed file there counts as before, and so does a
  file in a folder below it and every other file in the pull request: two
  pull requests that each change a note there, or each add one and also
  change the same package, still wait.
- When Mergepace can't tell that a file is new, it counts. That includes a
  file GitHub shows no contents for, such as a picture, and a pull request
  that changes 300 files or more.

Adding a folder is looser: two pull requests can then merge on the same
tests, so a test that reads all the files of the folder together can fail
only after both are on main. The page lists the "Looser:" line before it
saves. Where an organization or project locks the merge rules, or lets
repositories only make them stricter, a repository can't change its list:
locked, the server's list applies; "only stricter", only the folders the
server lists too. `lock.merge` with `mode: locked` holds it to the server's
list as well; the server's minimum (`mode: stricter`) doesn't cover it.

#### Folders that belong together

Some folders depend on each other although they hold different files: a
migration and the code generated from the schema, for example. Two pull
requests that each pass alone, one in each, can break main when they merge
one after the other, because the wait for a fresh base only compares
folders. List such folders in **Folders that belong together**, under
**Wait for a fresh base before merging**, one group on each line with its
folders joined by `+`:

```
backend/migrations + backend/db
api/*.proto + gen/**
```

or for every repository that doesn't set its own, as
`merging.linked_folders` in the server's `.mergepace.yml`. Each folder is
written from the repository's top; a glob works as in `Paths:` lines. The
list is empty by default, which changes nothing.

- A change in one folder of a group counts as a change in all of them, for
  this rule only. So after a merge that changed `backend/migrations`, a pull
  request that changes `backend/db` waits for tests on its updated branch,
  and two open pull requests, one in each, don't merge on the same tests.
- A file that changes no folder (a Markdown file or an image next to no
  code, a new file in a folder whose new files stand alone) doesn't count
  for its group either.
- When Mergepace can't read the list, every folder counts as belonging
  together: any change on main makes the next pull request wait.

Adding a group is stricter and saves at once. Removing one is looser: the
page lists the "Looser:" line before it saves. The same locks hold it as
the folders whose new files stand alone: where an organization or project
locks the merge rules, or `lock.merge` has `mode: locked`, the server's list
applies; under "only stricter" a repository can add groups to the server's,
never remove one.

A merge train already tests its pull requests together, so this matters
most for pull requests that merge one by one.

### Undo the merge by itself

`merge.auto_revert: true` (off by default) lets Mergepace undo a merge of
its own that broke main: when main's tests fail on a merge Mergepace made,
Mergepace opens a pull request that reverts it, within a minute. It's off
unless you turn it on, because it writes to the repository. Turn it on with
**Undo the merge by itself** under "When a merge breaks main" in "Slow
merging down" (below), or for every repository that doesn't set its own,
in the server's `.mergepace.yml`. Turning it on is looser, so the page lists
the "Looser:" line ("Mergepace may open a revert pull request by itself
when a merge breaks main") before it saves. A level above that locks it
off, or makes it "stricter" while off, keeps it off. A value Mergepace
can't read counts as off.

Today the setting is only saved: Mergepace doesn't open a revert pull
request yet. That comes in a later release; the stop after a bad merge
(above) works as before either way.

### Changing them on the Rules tab

**Merging › Speed** asks for **Merges an hour**, and **Merging › A merge
breaks main** asks what happens then: **Stop until a person resumes**, **Stop
until main works again** or **Keep going**, and whether Mergepace opens the
undo (see [Undo the merge by itself](#undo-the-merge-by-itself)). **Test again
after main moved** is under **Changed less often** in **Speed** (see [Only on a
fresh base](#only-on-a-fresh-base)). A lower number, a stronger stop, no undo or
testing again saves at once. A higher number, a weaker stop, the undo or not
testing again is looser: the panel lists the "Looser:" lines first and saves
only when you confirm. A choice you leave as it is keeps what is saved,
so a value the repository inherits stays inherited.

### For people's pull requests

Mergepace doesn't merge a person's pull request, unless it has the
[landing label](#land-a-pull-request-without-a-task): people often want to
pick when theirs lands. The rules still judge it, and GitHub can merge it for
them once the rules are met:

1. Make the merge rules check required (**Require Mergepace's check**, above).
2. On their pull request, the person presses **Enable auto-merge**.
3. GitHub merges it as soon as the check turns green, that is, once the
   rules are met (approvals, CI, risky files…).

Each person chooses for each pull request; nothing else needs setting up.

When a rule sends a person's pull request to a reviewer agent ("Reviewer agent
approves") and its tests have passed, Mergepace starts a reviewer for it, as
it does for an agent's pull request: the same limits, and one reviewer for
each commit. The Agents page counts it under reviewers, so it never says
nothing waits for a review while one does. Only the review is started:
Mergepace still doesn't merge the pull request. A draft, a pull request from
a fork, and a pull request whose rule asks for something else get no reviewer.

## In `.mergepace.yml`

The server's defaults can be set in its `.mergepace.yml`:

```yaml
merge:
  preset: people_approve
```

(`people_approve`, `small_changes`, `tests_pass` or `only_docs`; the older
`people_only`, `low_risk` and `agents_green` still work, as above.)

or in full:

```yaml
merge:
  rules:
    - name: Docs
      when: {only_in: ["docs/**", "**/*.md"], max_lines: 300}
      then: {kind: agent_merges}
  default: {kind: people, people: 1}
```

Kinds: `agent_merges`, `reviewer_agent` (with `reviewers: N`, 1 to 5; 0 or
left out means 1), `people` (with `people: N`), `never`. For example
`then: {kind: reviewer_agent, reviewers: 2}`. This `reviewers` (inside an
outcome) is a count; the list `merge: {reviewers: [...]}` at the top of
`merge` names the trusted reviewer accounts. They are different settings.
Conditions: `touches`, `only_in`, `labels`, `max_lines`, `max_files`,
`ci` (`passing` / `not_passing`), `alerts` (`none` / `some`), `opened_by`
(`agent` / `person`), `outside_paths` (`true`).

`agent_checks: true` under `merge:` (with a preset, rules or alone) makes
every pull request need the checks agents report to pass ([agent
checks](#agent-checks)). Off by default.

`needs_no_tests: [docs/**]` under `merge:` lists the folders whose changes
may merge with no tests ([Needs no tests](#needs-no-tests)). Empty by
default.

## The server's minimum: failing tests block every merge

Every server has a minimum that each repository's rules are decided with:
**failing tests block every merge**, whatever a repository's own rules say.
A repository whose own rules put "Risky files: the agent merges it" before
"Tests not passing", or leave the tests line out, still can't merge while its
tests aren't passing. Nothing needs setting up: it is on by default.

A pull request may merge only if both the minimum and the repository's own
rules allow it. When the minimum is what holds it, `can_merge` and the merge
rules check say so: "Tests not passing" is the line, and the reason reads
"Line 1 (Tests not passing), from this server's minimum". When both allow
it, the repository's own line is shown.

Whoever runs the server can change the minimum, or turn it off, in the
server's `.mergepace.yml`, under `lock:`:

```yaml
lock:
  merge:
    mode: stricter          # open | locked | stricter
    floor:                  # only with mode: stricter; decided with every repository's rules
      rules:
        - name: Tests not passing
          when: {ci: not_passing}
          then: {kind: never}
      default: {kind: agent_merges}
```

- Leaving `lock:` out, or writing a `lock:` section without `merge`, keeps
  this minimum. `mode: stricter` without a `floor` keeps it too.
- `lock: {merge: {mode: open}}` turns it off: each repository's own rules
  alone decide.
- `mode: locked`: the server's own `merge:` rules are decided with every
  repository's rules, so a repository can only add to them.
- A `floor` takes rule lines and a default, written as the `merge:` rules
  above (no preset), and `agent_checks: true` to make every repository
  need [agent checks](#agent-checks) to pass. Its lines are decided with the pull request as the
  server sees it: its risky files are the default list added to the
  repository's, a pull request counts as an agent's when the server's
  `agents:` or the repository's says so, and a trusted reviewer account
  counts only when the server's `merge: {reviewers: [...]}` lists it.

The other settings under `lock:` (`label`, `sources`, `agents`, `aim_hours`,
`claim_minutes`, `instructions`, `risky_files`, `reviewers`,
`agent_detection`, `launchers`, `start_budget`, `starts_paused`,
`agent_rules`, `references`) each take `{mode: open | locked | stricter}`.
They are checked when the server starts but don't change anything yet.
`stricter` is only for settings that have a stricter direction (`agents`,
`risky_files`, `reviewers`, `agent_detection`, `start_budget`,
`starts_paused`); on another one the server stops with, for example,
"lock.label can be open or locked.". A misspelt setting stops it with
"Unknown setting under lock: "agent". Known settings: label, sources,
agents, …", so a typo never leaves a lock out silently.

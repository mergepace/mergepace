# Workspaces: one place for a team, two places for settings (approved 2026-12-19)

> **Newer: [`docs/design/lean`](../lean/README.md) (owner, 2026-12-26).** It wins over this file for the workspace's tabs (Home, Defaults, People, Workspace) and for projects, which are now groups on Home. What a workspace is, its roles and how settings apply stay as written here.

Owner, 2026-12-19. **This design wins over `docs/design/projects` wherever they differ** (levels, projects, linking, people, the organization pages and their words). `docs/design/app` still decides how every page looks; this design decides what the pages are about and where things live. Nothing here loosens a rule, a budget or an access check.

## Why

The organization pages were hard to follow:

- "Organization" meant two things: the code host's organization (a GitHub organization or account) and Mergepace's own organization that code accounts are "linked" into.
- A setting could come from four places (server, organization, project, repository). Every row said where it came from and what the levels below may do, so nobody could see what had actually been changed.
- The organization opened on a long wall of rules, with tabs (Projects, Linked, People, Rules, How much) named differently from a repository's.
- Projects were a settings level few people used, made on one page, filled one repository at a time from another.
- The home page was a flat list of repositories with no sense of whose they are.

## Goals

- One **workspace** per team, independent of any code host: GitHub today, GitLab, Bitbucket or other sources later.
- Settings in **two places**: the workspace's defaults, and a repository's own changes. Never a third.
- **Projects** are shared groups for finding things and adding up numbers. They hold no settings.
- **People** get one role, on the workspace. Everyone in a workspace sees the same projects and the same numbers, so a big team works from one picture.
- Works the same for one person with three repositories and for a large organization with hundreds.

Non-goals: new merge or budget behaviour; changing what a role may do; work-tracker connections at workspace level (they keep their current home and move here later as a source).

Anti-goals: a page that shows "from this server" on every row; a setting whose source takes more than one glance; a project that quietly changes rules; anything that loosens on migration.

## Approaches considered

1. **Reshape what exists (chosen).** The database already has Mergepace's own organization (its own ID and name) that code accounts link into, and settings already sit at an organization level. It becomes the workspace; links become connected sources; project settings are copied onto their repositories once, then projects keep only grouping. In the code the word becomes "workspace" everywhere, in one mechanical change, so the model reads as it works. Least risk, keeps all data and history.
2. **New workspace tables.** Cleaner from scratch, but a large migration through access, settings and history for no gain over (1) once the code is renamed.
3. **Screens only.** Rename pages and hide project settings. Fast, but the four-place resolver and the GitHub-shaped words would stay underneath and leak back.

## Words

| Was | Now, on screen |
| --- | --- |
| organization (Mergepace's) | **workspace** |
| linked organization, code account, Linked | **connected source**; the page section is "Connected"; each one is named by its host: "GitHub organization fabrikam", "GitHub account octo-owner" |
| level, inherited, override | none. A repository's setting shows **Workspace default** or **Changed here** |
| project (settings level) | **project**: "a group of repositories your team follows together" |
| How much | **Team** (same name as the repository tab) |
| this server, server default | **Mergepace default**, shown only where it stops a change: "Fixed on this server" |
| Locked by organization | **Set by the workspace**: "Only workspace admins can change this" |

"Organization" appears on screen only as part of a source's name ("GitHub organization fabrikam"). It joins the "Never on screen" list of `docs/design/app` otherwise, with "level", "inherited", "override" and "linked".

## The model

```
Workspace "Fabrikam"            name, address /w/fabrikam, plan
├── People                      one role each: Viewer · Member · Admin · Owner; company sign-in
├── Connected sources           GitHub organization fabrikam, GitHub account octo-owner, (later) GitLab group …
│     └── repositories          every repository of a connected source belongs to this workspace
├── Projects                    named groups of its repositories; no settings
└── Defaults                    Rules and Team values for every repository here
       └── a repository's own changes   (Changed here, or Set by the workspace)
```

- **Workspace.** Made in Mergepace, named by people, never derived from a code host. Address `/w/{slug}`; old slugs redirect for 90 days (as organizations' did).
- **Connected source.** A code account on a code host (and later a work tracker). A source belongs to **one** workspace at a time. Moving it to another workspace is "Move to another workspace": it needs Admin on both workspaces, and its preview lists what gets looser first ("Looser:") and needs a second confirm when anything does, as moves do today. Its sealing key, launchers and this period's counts move with it. Repositories follow their source.
- **Repository.** In exactly one workspace (its source's). Its own changes stay with it; when its source moves, its changes move with it and the new workspace's defaults apply to everything else (preview lists "Looser:" first).
- **Project.** A named group of repositories inside one workspace. A repository is in **at most one** project, so project totals add up to the workspace's. Any Member can make a project and add repositories; renaming and deleting need Admin. Deleting a project only removes the group. Projects may mix repositories from different sources.
- **People.** Roles are given on the workspace only: Viewer (sees every page, setting, number and task title in the workspace, never code), Member (also pauses agents, makes and fills projects), Admin (also changes defaults, makes rules stricter, gives Member and Viewer, connects sources), Owner (also gives every role, renames, deletes, plan). The code-host owners of the account a workspace was made from are its Owners; owners of accounts connected later start as Admins, and an Owner can raise them (owner, 2026-12-19). Opening code and references still follows the code host's own access. Company sign-in is a section of People.
- **Plan.** One plan per workspace (cloud only): merges from all its sources count together toward its monthly limit. Moving a source moves this period's counts with it.
- **Shared budgets.** A budget shared by several repositories lives only on the workspace. It covers the whole workspace or a chosen set of its repositories ("Mobile app's budget: $100 a week for fabrikam/ios and fabrikam/android"); a repository's own budget applies as well. This is the one place a project's name may label a setting, and it never changes rules.
- **Defaults.** The workspace sets the values every repository uses unless it changes them. For each default, a workspace Admin can choose **Repositories may change this** (default), **Only stricter**, or **Set by the workspace** (repositories can't change it). These are today's open / stricter / locked, at the one level where they are needed.
- **Mergepace default.** The server's file stays the floor under every workspace. It has no page. It appears only on a control it stops ("Fixed on this server: whoever runs Mergepace can change it") and in a workspace's history when the server's value changed what applies.

### Resolving a setting

For a repository: its own value if it has one (and the workspace allows it), otherwise the workspace's, otherwise the Mergepace default. Merge rules are still used as a whole set: a repository either uses the workspace's set or its own. Budgets still add up (a repository's own budget applies as well as the workspace's). The "Looser:" check and "only stricter" work exactly as today, with one level above the repository instead of two.

## One person, a big organization

- **First install (zero extra steps).** Installing Mergepace on a code account makes a workspace named after that account and connects it, with the installer as Owner. Someone who already has a workspace is asked one question first: "Add GitHub organization fabrikam to workspace Fabrikam, or make a new workspace?", with the existing one picked.
- **One workspace.** The app opens straight on it. The switcher shows its projects and repositories; the word "workspace" appears only in Settings and the switcher's header.
- **Several workspaces.** The home page (`/`) shows one card per workspace with its answer sentence and state edge, problems first. The switcher lists workspaces, then their projects and repositories.
- **A big team.** Everyone in the workspace sees the same Home, the same projects and the same numbers. An admin sets defaults once; "Changed in 4 repositories" on any default lists them, so drift is visible at a glance and fixable with "Use the workspace value" on each.

## Screens

All pages follow `docs/design/app` (look, parts, words, one question per page). Mockup: `docs/design/app/mockups/Workspace.dc.html` (replaces `Org.dc.html`) and the switcher in `AppBar.dc.html`.

**Workspace tabs** (pine app bar, same component as a repository's): **Home · Rules · Team · People**. Settings (name, address, connected sources, plan, delete) is the app's Settings page, section "Workspace".

- **Home** (`/w/{slug}`): answer card ("12 repositories. 2 need you; the rest are moving."); **Needs you** across the workspace (at most 3, then "N more"); **Projects**: one section per project with its repository cards (answer sentence, state edge, sparkline), then "Not in a project"; "Make a project" in the page head (the one filled button); **This week** totals with a link to the workspace Report. With 3 or more repositories outside any project and no project yet: one line "Group repositories your team follows together." with "Make a project" (text and a link only).
- **Project** (`/w/{slug}/p/{project}`): the same Home narrowed to the project: its answer sentence, its repositories, its numbers, its Needs you. Page head: "Add repositories" (one checklist of the workspace's repositories, each with where it is now; one "Add" for all). Rename and Delete in a fold. No settings, ever: its page says "Projects group repositories. Their rules come from the workspace and each repository."
- **Rules** (`/w/{slug}/rules`) and **Team** (`/w/{slug}/team`): the repository's Rules and Team pages, the same sections in the same order and words, titled "Rules for every repository" and "Team for every repository". Each control shows its value and, only when it matters, one line: "Changed in 3 repositories" (a link listing them) or "Only stricter in repositories" / "Set by the workspace". The lock choice folds under "Can repositories change this?" on each control. Nothing on these pages says where a value comes from unless it is a Mergepace default that stops a change.
- **People** (`/w/{slug}/people`): roles from the code hosts (read-only, with a link to change them there), roles given here, invite links, company sign-in. One page for the whole workspace.
- **Settings › Workspace**: name and address; **Connected**: each source with its repositories count, "Move to another workspace", "Disconnect" (with preview), and "Connect another account" (choices per code host: GitHub today); plan (cloud only); delete the workspace (with its preview).

**A repository's pages** (Today · Work · Team · Rules) gain only this:
- the path above the title: "Fabrikam › Mobile app › fabrikam/ios", each a link;
- on Rules and Team, a control the repository changed shows **Changed here** with "Use the workspace value"; one the workspace set shows **Set by the workspace** with its value as text and who can change it; everything else shows nothing extra (it is the workspace default);
- a one-line summary at the top of Rules and Team when anything differs: "This repository changes 2 workspace defaults." (each a link to its control).

**Switcher** ("Find a repository or project"): the current workspace's projects, each with its repositories, then "Not in a project"; other workspaces below, folded. Search matches keep their project above them. State labels as today (the worst of a group's).

**Routes.** New: `/w/{slug}`, `/w/{slug}/p/{project}`, `/w/{slug}/rules`, `/w/{slug}/team`, `/w/{slug}/people`, `/w/{slug}/report`. Old `/o/{owner}…` routes redirect to the workspace that holds that source (`/o/{owner}/rules` → `/w/{slug}/rules`, `/o/{owner}/how-much` → `/w/{slug}/team`, `/o/{owner}/linked` → Settings › Workspace › Connected, `/o/{owner}/p/{id}/…` → the project page). Repository routes `/r/{owner}/{name}` stay for now; a host-free repository address is later work.

## Moving today's data across (one migration, in order)

1. Every Mergepace organization becomes a workspace (same ID, name and slug). Every code account that is installed or has repositories and isn't linked anywhere gets a workspace of its own, named after it, with its owners as Owners. Accounts named in the server file's organizations and pending links go to the workspace of the account they are linked with, or one of their own.
2. **Defaults.** Where all of a workspace's sources agree on an organization-level value, it becomes the workspace default with its lock. Where they disagree, the workspace takes the **strictest** of their values (so repositories added later never get a looser one), and every repository whose source had a different value gets that value copied as its own, so its behaviour doesn't change.
3. **Projects.** Each project's values are copied onto each of its repositories that doesn't set its own. A locked project value becomes **Set by the workspace** on each repository; an only-stricter one becomes **Set by the workspace, may be made stricter**. Project rules for agents and references **add** to each repository's own (they added up before, so nothing is dropped). A project's shared budget becomes a workspace shared budget for exactly its repositories, with this period's spend and open reservations kept. Project launchers, connections and references move to each of its repositories (one record shared by them, secrets not unsealed); an open project pause becomes the same pause on each repository. Then projects keep only their name and members; `deleted_projects` stay as history.
4. **Roles.** Roles given on an organization become workspace roles. Roles given only on a project are capped at **Member** (project Admins and Members become Members; Viewers stay Viewers); invites and group grants from company sign-in follow the same rule. Owners see once on Home who now sees more and whose role was capped ("3 people now see every project here; 1 project Admin is now a Member. Check People."). Nobody loses sight of anything they could see.
5. **Plans and keys.** Plans, monthly counts and cap grace move from each code account to its workspace (counts added together for the period). Sealing keys stay per source.
6. **History.** Every copied or moved value writes one history entry ("Copied from project Mobile app when projects became groups"). Project and organization history stays readable on the workspace's history. The merge decision of every open pull request in a changed repository is checked again, as after any rules change.
7. The migration runs in one transaction and is safe to run twice. If it fails, the server doesn't start and says why, like any failed migration; there is never a mix of old and new shapes, so the levels code drops the project kind in the same release.

## API and MCP

- `/api/v1/workspaces` (list, read, rename), `/api/v1/workspaces/{slug}/sources`, `/api/v1/workspaces/{slug}/projects` (groups only: name, repositories), `/api/v1/workspaces/{slug}/people`, `/api/v1/workspaces/{slug}/settings` (defaults with locks).
- `/api/v1/orgs…` keeps answering for one release as an alias of the workspace it maps to, with a `Deprecation` header; project settings endpoints answer 410 with "Projects no longer hold settings: set it on the workspace or the repository."
- MCP tools don't change; anything that named an organization names the workspace.

## In the code

- One mechanical change renames the organization concept to workspace in Go names, tables (`orgs` → `workspaces`, `org_links` → `workspace_sources`), routes and templates, with no behaviour change, before anything else is built. Code-host owners stay `host_owners`.
- `internal/levels` keeps three kinds: Mergepace default (server), workspace, repository. The project kind is removed in the same release as the migration. A repository value gains who set it and its lock ("set by the workspace", or "set by the workspace, may be made stricter"), so a locked or only-stricter value copied down keeps its meaning.
- Tables still keyed by a code account's login (`org_keys`, `org_repos`, `org_deletes`, `org_plans`, `org_month_merges`, `org_cap_grace`, `org_file_projects`, `org_pending_links`) gain the workspace ID where the design needs the workspace (plans, counts, deletes); sealing keys stay per source. Every `level_kind` check, `grants`, `invites`, `level_rechecks`, `level_pause_periods` and `usage_buckets` lose `project` in the same migration.
- Everything keyed by stable IDs as today: workspace by its UUID, source by `(host, owner_id)`, repository by `(host, repo_id)`.

## Tests (fixed data, no code host)

- Resolving: repository value, workspace value, Mergepace default; only-stricter and set-by-the-workspace refuse a looser repository save with the reason; merge rules as a whole set; budgets add up.
- Migration on fixed data: two sources that agree; two that disagree (workspace takes the strictest, repositories keep their old value, a repository added afterwards gets the strictest); a locked and an only-stricter project value; project rules for agents added to a repository's own; a project budget mid-period keeps its spend; project launchers, connections and an open pause on each repository; a project Admin capped to Member; a later source's owners as Admins; plan counts added; running twice changes nothing.
- Pages: workspace Home with and without projects, the nudge at 3 ungrouped repositories, project page has no settings, "Changed in N repositories" lists the right ones, a repository shows "Changed here" / "Set by the workspace" only where true, old `/o/` routes redirect, the switcher's order. Every page passes the `docs/design/app` page checks (no "organization", "level", "inherited", "linked" on screen outside a source's name).

## Build order

1. Rename organization → workspace in code, tables and routes (mechanical, no behaviour change; old routes redirect).
2. Levels: drop the project kind behind the migration; "set by the workspace" on repository values; the migration with its tests.
3. Workspace Home and project pages (replaces App 12 "Organization home").
4. Workspace Rules and Team (reuse the repository's pages with a "for every repository" mode) and the repository's "Changed here" markers.
5. People (roles on the workspace, invites, company sign-in) and Settings › Workspace (connected sources, move, disconnect, plan, delete).
6. Install flow (make or pick a workspace), the home page for several workspaces, the switcher.
7. Docs: `docs/guide/organizations-and-projects.md` becomes `docs/guide/workspaces-and-projects.md` (the old page redirects); `concepts.md`, `getting-started.md`, `what-mergepace-keeps.md`, `troubleshooting.md` and the API reference use the new words. Each step above also updates the guide pages it changes and adds its What's new entry in the same pull request, so the docs never describe a page that's gone.

## Left to the builder

Storage of "set by the workspace"; the exact SQL of the migration; how the switcher loads large workspaces (it must stay within the page rules: first byte from saved data).

## Amendment (owner, 2026-12-23): the screens don't wait, New workspace and Invite people in plain sight

Where this section differs from the ones above, it wins.

**Why.** The rename shipped before the screens did. People met a page titled "Workspace" whose menus said "organization", with New organization at the end of a menu and invites below the fold of the third tab. Two questions had no visible answer: how do I add a workspace, and how do I invite someone?

**Order.** The screens are built at the same time as the data move (steps 2 to 7 of "Moving today's data across"), not after it. A screen that needs moved data (projects without settings, "Changed here", moving a source between workspaces) still waits for it; until then its page shows today's behaviour in the new words. Tasks that share files take turns through `After:`.

**Getting around**
- The home page (`/`) with several workspaces: "Your workspaces" with **New workspace** as its filled button. Each workspace is a section, the ones that need a person first, with its repositories under it (name, agents working, what needs you), **Invite people** for whoever may invite, and **Open**. One search box.
- The switcher lists every workspace with its repositories under it; other workspaces are **not** folded. The one you are in comes first. A workspace with no repository yet is listed too. It ends with **New workspace** and **All workspaces**.
- **New project** always opens the workspace you are in. Where there is no such workspace (the home page with several), it isn't offered: a project is made from its workspace.

**Workspace Home.** **Invite people** is the filled button in the page head, for whoever may invite; **Make a project** is the plain one beside it. For everyone else Make a project is the filled one.

**People.** One form, "Invite someone": pick a role (Viewer, Member, Admin; Member picked first), then either **Copy an invite link** or type one or more email addresses and **Send**. Giving a role by code-host login is folded under it ("Or add them by login"). Company sign-in is a fold.

**Invites by email**
- An invite sent by email is the invite link of today, sent for you: one link per address, works once, for 7 days, with the role picked. Who may invite, and which roles they may give, don't change.
- The email goes through the server's email notifier. On a server without one, only the link is offered and nothing about email shows.
- The address is kept, sealed, only until the invite is used, withdrawn or expired, so the open invites can say who each is for. It is never logged, and never sent to a model.
- At most 20 addresses at a time and 50 a day for each workspace. Past that, the form says so and offers the link.
- The email says who invited them, to which workspace, with which role, and until when. Text a person typed (the workspace's name) is shown as text, never as a link.
- The account that joins doesn't have to have that email address: the link is the key, as today.

**New workspace.** One page: its name, then "Where's the code?" (a code account Mergepace isn't on yet, one the person owns that is free, or "Skip for now"). It opens the new workspace's Home, with Invite people at the top. An account that is in another workspace is offered only once moving a source is built.

**Delete** moves from Rules to Settings › Workspace.

**Extra tests:** the home page and the switcher with none, one and several workspaces, and with one that has no repository; New project from each page opens the right workspace; Invite people shows only for those who may invite; an email invite is refused past each limit, for a role the person may not give, and with no email notifier; the address is gone once the invite ends; a browser test makes a workspace, invites by link and by email, and joins.

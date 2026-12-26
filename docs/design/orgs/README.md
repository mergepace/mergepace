# Organizations made in Mergepace (design, 2026-11-28)

Owner request (owner, 2026-11-28 13:07–13:20): with one repository, app.mergepace.com always opens its Today, and nothing on screen leads to projects or organizations. "How are we supposed to create projects and organizations then? GitHub shouldn't be the only source: other git hosts will come, and other task tools. An org could be on multiple things." Decided the same day: **an organization is made in Mergepace**, and it ships **before launch** (30 Nov).

> This design amends docs/design/projects, docs/design/hosts, docs/design/access, docs/design/launch ("Limits per organization on a shared server"), docs/design/stats, docs/design/usage and docs/design/ui. Where they say "organization" for a code host's namespace, read "code account" below. Where they disagree with this file, this file wins.

## Problem

- **"Organization" means a GitHub owner today.** The `orgs` table is keyed `(host, owner_id)`; it is made when the GitHub App is installed, and every level above a project (settings, locks, People, How much, sealing keys, the shared server's limits, deleting data) hangs from it. Nobody can make one, and a company whose code sits on GitHub and GitLab, with work in Jira, is two or three "organizations" that share nothing.
- **The hosts design (2026-11-07) half fixed it.** Projects belong to Mergepace and may mix hosts, but each repository still resolves against its own code host namespace, so a mixed project has no single parent and its pages split every setting per namespace.
- **Nothing leads there.** Organization and project pages exist (`/o/{owner}`, `/o/{owner}/projects`), but the only links to them are on All repositories, which a person with one repository never sees.

## Who has it

- A company with code on two hosts (or two GitHub organizations) and work in a tracker, who wants one place for its people, rules, budgets and connections.
- A person with one repository today, who must be able to find and grow their organization (a second project, a teammate, a Jira site) without typing a URL.
- An agency with one organization per client, each holding that client's code and tracker.

## In and out of scope

In:
- **Organization**: made in Mergepace, with a name and its own pages. It holds projects, people (roles and grants) and connections.
- **Code accounts** linked to an organization: a GitHub organization or personal account, a GitLab group or user, later any host's namespace. Each is linked to at most one organization.
- **Work sources** (Jira site, Linear workspace, any tracker connection) owned by an organization and used by its projects.
- Levels **server › organization › project › repository**, with one parent each again.
- Making one without an extra step on the first run; finding it from every page (header path and switcher).
- The move of today's data, the server file, API and MCP, tests.

Out:
- An organization inside another (no nesting), or a repository in two organizations.
- Paid plans or billing per organization (none exist).
- Moving a project between organizations (later; today: make it again).

Success measure: with a single repository, app.mergepace.com shows its project with **New project** above it, and from any page one click reaches **New project**, **New organization** and his organization's page; a GitLab group and a Jira site linked to the same organization feed one project whose Rules show one value per setting ("From organization FABRIKAM").

## Words on screen

| In the code | On screen |
| --- | --- |
| `org` (Mergepace) | "organization", with its name: "organization FABRIKAM" |
| code account (`host_owners`, the hosts design's `codehost.Owner`) | the host's noun from its adapter, always with the host title: "GitHub organization mergepace", "GitLab group acme", "your GitHub account octo-owner" |
| work source (a tracker connection at the organization) | "Jira site acme.atlassian.net", "Linear workspace Acme" (adapter nouns) |
| link / unlink | "Link to FABRIKAM" / "Unlink from FABRIKAM" |

A code host's own "organization" is never called just "organization": the host title always comes first, so the word alone means Mergepace's. The projects design's "your account octo-owner" level label goes away (a personal account is a code account like any other).

## The model

- **An organization** has a stable ID (UUIDv7), a name (1–60 characters, unique per server whatever the letter case) and a slug for its address (`/o/{slug}`; lower case letters, digits and `-`, from the name, changeable; the old slug redirects for 90 days and can't be taken by another organization in that time).
- **A code account is linked to at most one organization**, keyed `(host config ID, owner stable ID)` (projects design "Stable identities"). Linking needs **owner of that code account from its host** (GitHub: organization owner, or the account itself; GitLab: Owner of the top-level group, or the user), read fresh, **and** Admin of the organization. Unlinking needs either, but never only a role given in Mergepace: it makes the account's repositories looser (owner, 2026-12-26).
- **A project is in exactly one organization.** It may hold repositories from any code account linked to that organization, on any host, and none from elsewhere. This replaces the hosts design's "Projects can hold repositories from anywhere": a project keeps mixing hosts, but inside one organization, so it has one parent.
- **A repository is in at most one project** (as today). A repository whose code account isn't linked to any organization, or that no project links, gets nothing: no hand-outs, no check, no merges, no stats (hosts design "Repositories the host gives access to but no project links").
- **Work sources** are connections whose owner level is the organization (access design "Connections"); their "may serve" list names the organization's projects or repositories. A project picks its task sources from them (hosts design section 2). Two organizations may each connect the same Jira site; each connection serves only its own organization.

### Levels and values

**repository › project › organization › server**, nearest that sets it wins. Everything the projects design works out "at a level" (`@risky`, trusted reviewers, which changes come from agents, the merge rules set, usage budgets, locks, only stricter) is again worked out with one parent per level.

The hosts design's per-namespace resolution ("From organization fabrikam (2 repositories) · From organization acme (1 repository)", locks binding only a namespace's own repositories, the combined floor per namespace) goes away: a code account carries no settings. What was set on today's `orgs` rows moves to the organization made for it (see "Moving today's data").

### Roles

Access design roles (Owner, Admin, Member, Viewer) at the organization come from:
- **Its maker**: Owner.
- **The host**, read live: an owner of a linked code account is Owner of the organization (they could link it only together with an organization Admin, so both agreed); write on at least one of its repositories is Member; read is Viewer.
- **Grants** on its People tab (access design), including identity provider groups ("Your company" sign-in is set up at the organization, by its Owner with a code host sign-in in the session, as the access design says for organization owners).

**Nothing that can loosen merging or steer agents is open without a code host role** (access design success measure, unchanged). Every action the access design gives to "same as looser" at the organization or a project (looser values, unlocking, rules for agents, instructions, references, task sources, launchers, trusted reviewers, which changes come from agents, label, claim length, connections in use) needs **admin from its host on every repository it applies to**, read fresh; otherwise the save names the repositories where the person isn't admin and changes nothing. At an organization with no repository yet, its Owner may save (nothing is served). Stricter changes follow the grants. A repository that joins later can't inherit a value nobody with a role on it approved: linking its code account or adding it to a project shows the move preview with its "Looser:" lines and needs its admin.

### On a shared server

The launch design's limits per organization, the per-organization sealing keys (#983, `org_keys`) and deleting an organization's data all move from the code account to the organization:
- **Limits** count the organization's repositories; a person may make at most 5 organizations on a hosted server (server file `limits.orgs_per_account`, unset on self-hosted servers = no limit).
- **Sealing keys** are per organization ID; every secret of its connections and launchers is sealed with its key.
- **Deleting an organization** (its Owner, a fresh sign-in, typing its name) deletes its projects, settings, history it owns, connections and key, and unlinks its code accounts. **Removing the App from a code account** (or a GitLab connection lost) unlinks that account only: its repositories stop being served and leave their projects, and the organization keeps everything else. Both write an audit entry and are listed on the organization's page for 30 days ("GitHub organization mergepace was unlinked on <date>: the app was removed").

### Monthly merge cap and plans (amendment, owner, 2026-12-19)

This amends the monthly merge cap (#90) and the plan provider plug-in point (#91). Prices and plan numbers stay in the hosted service's own repository; this repository only reads the numbers a plan gives.
- **What counts:** a merged agent pull request counts once in its organization's calendar month (UTC). People's pull requests, closed ones, and any merged into a repository the code host says is **public** never count. No visibility (or private, or internal) counts.
- **At the cap nothing stops at once:** the organization keeps its full pace for **7 days** from the first run that sees the cap reached (one grace a month, saved, so restarts and server copies keep it). After that its repositories run at the **Low** preset (2 agents at once, 10 starts a day, 1 reviewer, or their own values when smaller) until the month ends or its plan changes. Merges, reviews and fixes always go on.
- **Fail closed:** a monthly count that can't be read holds new work (finishing work goes on), as #90 did; a plan that can't be read is the same, and starts no grace.
- **Plans:** a plan provider adapter (outside this repository) sets an organization's plan: its merged pull requests a month (0: no cap) and its checks with the hosted service's own model a month. Without a provider, or for an organization the server file makes `unlimited`, the server file and `recovery.checks_a_month` decide, as before. A plan's checks replace `recovery.checks_a_month` for the hosted model and may be higher: both are the host's limits on its own model, not an organization's setting, so no "Looser:" step applies. A change that ends a plan applies only to the plan in force.
- **Seen before it bites:** from 80% of the cap, All repositories shows "N of CAP merged agent pull requests this month · resets <date>" and a Needs-you item; with a provider, **Upgrade** for an admin of the owner, read fresh, which opens the provider's page.

## Screens

### Getting around (fixes the 28 Nov report)

- **Every page's header shows where you are**, each part a link: "FABRIKAM › Mergepace › mergepace/mergepace" (organization › project › repository). With one project of one repository, the project part is left out (the repository is the project, hosts design "one-repository project").
- **The switcher** (the header's organization name) lists the person's organizations, their projects and repositories, search first, and always ends with **New project** and **New organization**. It is there with one repository too.
- **The home always lists projects** (hosts design "Your projects"), with one repository too (owner, 2026-11-28: replaces the 20 Nov "with one, it opens directly"). Projects are grouped under organizations only when the person is in more than one; **New project** sits above the list. Set up still opens first while a repository's setup isn't done.
- The server admin's "Organizations" link (`/admin`) lists organizations, with their code accounts under each.

### The organization's page

`/o/{slug}`, tabs **Projects · Linked · People · Rules · How much** (the 20 Nov layout's "Projects · Rules · How much", plus Linked and the People tab that exists):

- **Projects**: its projects, problems first; **New project**.
- **Linked**: "Code and work linked to FABRIKAM". Code accounts ("GitHub organization mergepace · 3 repositories in projects · Unlink") and work sources ("Jira site acme.atlassian.net · serves Mobile app · Remove"). **Link code** (buttons per host the server lists; picks or installs as the hosts design's step 1, then lists the code accounts where the person is owner; others show as text: "Ask an owner of GitHub organization acme to link it") and **Connect work** (hosts design step 2's choices, saved at the organization).
- **People**, **Rules**, **How much**: as the access, projects and ui designs, at this level.

Its name and slug are edited in place at the top (Owner); **Delete organization** sits at the bottom of Rules › More.

### First run and New project

The hosts design's "Make a project first" flow, with the organization made on the way, with no step of its own:
- **Step 1 (Where's the code?)** shows, above the project's name, "In organization [mergepace]" prefilled from the first code account picked and editable in place. "Make the project" makes the organization (if the person has none), links the picked code accounts to it and makes the project, in one save. A code account already linked to another organization shows "linked to [name]" in the list and can't be picked there.
- A person in one organization never sees a choice: New project goes into it. In several, the field is a pick list, defaulting to the organization of the page they came from.
- **New organization** asks only its name, then opens its Linked tab with **Link code** filled.

## Moving today's data

Testing data may be dropped (owner, 2026-11-07), but settings Alex set are kept:
1. Each `orgs` row (a code account today) becomes a `host_owners` row, and gets an organization of its own, named after its login (slug = the login, so `/o/mergepace` keeps working), linked to it.
2. Its projects move into that organization; its `level_settings` rows with `level_kind = 'org'` are rekeyed to the organization's ID with their versions and history; its `org_keys` key and `org_repos` places move to the organization ID.
3. Owners of the code account (from the host, live) are its Owners; existing grants at the old level stay, at the organization.
4. The move is one migration, safe to rerun (it skips what's done), recorded in `levels_migration`.

## Server file, API and MCP

- **Server file**: `orgs:` with each organization's name, slug, linked code accounts (`host` + owner path) and projects (`name` + repository paths). The file wins over screens for what it lists (as `projects:` in the hosts design). Without sign-in, whoever may edit repository settings (`canEdit`) may make organizations, link code accounts and make projects; levels stay read-only on screen, as today.
- **API**: `GET /api/v1/orgs` (the caller's), `GET /api/v1/orgs/{slug}` (name, linked accounts, projects); settings at `/api/v1/orgs/{slug}/settings` replace the owner-keyed routes, which redirect for 90 days.
- **MCP**: `my_repos` and `repo_status` answer with the repository's organization and project names; no new tools.

## Agnostic and safe

- Nothing outside `internal/codehost/<kind>` names a host; "GitHub organization", "GitLab group" come from each adapter's nouns.
- A code account Mergepace can't read (App removed, token lost) fails closed: its repositories stop, the organization's Linked tab and Today say so.
- Linking can't widen what anyone reaches: the code account's owner and the organization's Admin both act; a code account is in one organization; a project only holds its organization's code; connections serve only their organization (access design "same organization" read as this organization).
- Events first: linking, unlinking and App removal act on the host's installation events; nothing polls for them.

## Tests (fixed data, no real hosts)

- Make an organization, link a GitHub fake and a GitLab fake account, one project with a repository from each: one value per setting, "From organization FABRIKAM"; an organization lock binds both repositories.
- Linking needs both roles: an organization Admin who isn't owner of the code account is refused with "Ask an owner of …"; an owner who isn't Admin of the organization is refused; a code account already linked elsewhere is refused, naming its organization only to its owners.
- A project can't take a repository from an unlinked code account; unlinking a code account removes its repositories from their projects with the audit entry; their webhooks are dropped after the installation check.
- A looser organization save is refused for someone not admin on every repository below, naming them; at an organization with no repository its Owner may save.
- Removing the App from one code account leaves the organization's other accounts, projects and connections working.
- The migration: one organization per old `orgs` row, settings and versions kept, `/o/{login}` resolves, a rerun changes nothing.
- The header path and switcher (with New project and New organization) render on Today with one repository; the home lists that one project and doesn't redirect.
- Hosted server: the sixth organization by one account is refused with the limit's sentence; a deleted organization's secrets can't be opened (its key is gone).
- The made-up host and tracker (`codehosttest.Fake`, `sourcetest.Fake`) run the whole flow, as the hosts design requires.

## Build order (each with tests; all `launch`, before #942–#944 where they touch the same code)

1. **Header path and switcher on today's pages** (before any storage change): "[owner] › [project] › [repository]" with links to today's `/o/{owner}` pages, the switcher's New project (opens `/o/{owner}/projects`); the home shows today's All repositories with one repository too, with New project above it (no redirect). Fixes the 28 Nov report on its own. (standard)
2. **Storage and the move**: `orgs` (Mergepace) and `org_links`, today's `orgs` renamed `host_owners`, `projects.org_id`, `level_settings` org keys, `org_keys` and `org_repos` by organization ID, the migration; `internal/orgs` (make, rename, link, unlink, delete, for a repository). No screen change. (strong, two reviewers)
3. **Levels and roles**: resolution through the organization (one parent), roles from maker, linked owners and grants, the "admin on every repository it applies to" rule, a project only holds its organization's code, unlinked code ignored. Replaces #942's per-namespace resolution. (strong, two reviewers)
4. **The organization's page**: `/o/{slug}` tabs Projects · Linked · People · Rules · How much; Link code, Connect work, Unlink; name and slug in place; Delete organization. (standard)
5. **First run and New project with the organization** (updates #943), New organization, the switcher on organizations; the home grouped by organization only with several (updates #944). (standard)
6. **Shared server**: limits per organization and `orgs_per_account`, sealing keys per organization, App removal unlinks one code account, the 30-day unlinked list. (strong, two reviewers)
7. **Server file `orgs:`, API and MCP** as above. (standard)
8. **Docs**: user guide "Organizations and projects", `docs/hosting.md` for `orgs:`, every docs page that says "organization" for a GitHub owner. (light)

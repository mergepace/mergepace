# Any code host, any tracker, projects first (design, 2026-11-07)

> **Amended 2026-11-28** (owner; docs/design/orgs): an **organization is made in Mergepace** and holds projects, people and connections; code host namespaces are **code accounts** linked to one organization. A project is in one organization and holds repositories from any host of that organization's linked code accounts, so it has one parent again: "Projects can hold repositories from anywhere" (per-namespace resolution, locks and floors per namespace) is replaced by the orgs design's "Levels and values" and "Roles". The first run makes the organization in step 1 with no step of its own. Where this file says otherwise, the orgs design wins.

> **Amended 2026-11-20** (owner; docs/design/ui, "Layout (amendment, 2026-11-20)"): with several repositories, the home is **All repositories**, grouped by project, with a "Not in a project" group for repositories outside any project; with one repository it opens directly. After launch, a project's and a repository's pages use the tabs **Today · Team · Rules** (Tasks, Usage and Setup tabs go: task sources to Rules › More, usage to Team › How much and the Report, Setup to the one-time flow).

Owner request (owner, 2026-11-07 12:07–12:10): people whose code is on GitLab and whose work is in Jira can't use Mergepace today. It must be agnostic about the code host as well as the tracker, and the app should show **projects** rather than repositories.

## Problem

- **The code host is GitHub everywhere.** Sign-in, the GitHub App, webhooks, reading pull requests, CI runs, the merge check, approvals, merging, the replay and every link on screen ("Open on GitHub") call GitHub directly. `route.Source` returns `github.*` types (AGENTS.md: "the target to move toward"), and 14 files in `internal/web` import GitHub packages.
- **Trackers are per repository.** `route.TaskSource.Tasks(ctx, repo)` (tasks design) and Jira (#341) read tasks for one repository. A Jira project usually feeds a whole product (several repositories), and its issues don't say which repository they're for.
- **The repository is the home.** Your repositories, `/r/{owner}/{name}` and the four repository tabs are where everything happens; projects are an optional grouping for settings (projects design). People think in products ("the mobile app", "Client X"), each with its repositories, its tracker and its agents.

## Who has it

- A team on GitLab (gitlab.com or their own server) with work in Jira.
- Anyone with a product made of several repositories who wants one place for its work, rules and agents.
- Later: Bitbucket, Gitea/Forgejo, Azure DevOps, and trackers such as Linear (#340) and GitLab issues (#342).

## In and out of scope

In:
- One **code host interface** with GitHub as its first adapter and **GitLab** as the second (gitlab.com and self-managed).
- Sign-in with GitLab, connecting GitLab groups, GitLab webhooks, merge requests, pipelines, approvals, merging and the merge check.
- **Trackers at the project level** (Jira first), with a rule for which repository gets each task.
- **Projects first** on screen: you make a project, then link code and trackers to it; the home lists projects, and a repository opens inside its project. A project may hold repositories from several organizations and hosts.

Out (later, each its own adapter on the same interface): Bitbucket, Gitea/Forgejo, Azure DevOps; CI systems apart from the host's own (Jenkins, Buildkite…; a `ci` adapter, as the integrations base already names); moving GitLab merge requests through merge trains (launch design, merge-queue adapter).

Success measure: a person signs in with GitLab, connects a group, picks a Jira project, and their agents take Jira issues, open merge requests and get them merged under the merge rules, with no step that names GitHub. GitHub users see no change in behaviour, only in layout (projects first).

## Words on screen

The adapter supplies the host's own nouns; the core never writes them.

| In the code | GitHub adapter | GitLab adapter |
| --- | --- | --- |
| host title | "GitHub" | "GitLab" (or the server's name an operator sets, e.g. "GitLab at acme") |
| change (pull request) | "pull request", "PR" | "merge request", "MR" |
| change ref | `#12` | `!12` |
| organization | "organization", "your account" | "group", "your account" (a user namespace) |
| repository | "repository" | "repository" (GitLab calls them projects; Mergepace never does, so "project" always means a Mergepace project) |
| task ref (issues) | `#12` | `#12` (GitLab issues, #342) |
| CI | "tests" (Actions runs) | "tests" (pipelines) |

"Open on GitHub ↗" becomes "Open on [host title] ↗". On a GitLab host, the empty Projects tab says: "These are Mergepace projects. A GitLab project is a repository here." (the projects design's "The word" sentence, supplied by the adapter).

## 1. The code host interface

New package `internal/codehost`, area `code_host` on the integrations base (`docs/integrations.md`). The core (`route`, `mergerule`, `approvals`, `dispatch`, `pace`, `stats`, `replay`, `web`, `mcp`, `cigate`) uses only its types. GitHub's code (`internal/github`, `internal/ghapp`, `internal/auth`'s GitHub sign-in) becomes `internal/codehost/github`; GitLab is `internal/codehost/gitlab`.

### Neutral types

`Host` (config ID, kind, base URL, title, nouns), `Owner` (stable ID, path, kind: group or person), `Repo` (stable ID, owner ID, path, default branch, visibility, web URL), `Change` (number, ref text, title, head branch, head SHA, base, author account ID, draft, state, labels, files on request, web URL), `Run` (ID, SHA, branch, status, conclusion, started, finished, name), `Review` (account ID, verdict, SHA, time), `Comment` (account ID, body, time), `Account` (stable ID, login, display name). Every stored key uses `(host config ID, stable ID)`; paths and logins are only for display and the API (projects design "Stable identities", access design, #389, #390).

### What an adapter does

| Part | Required | Used for | GitHub | GitLab |
| --- | --- | --- | --- | --- |
| Read: repos, changes, files, runs on a branch, queued runs, commit → change | yes | routing, pace, stats, replay, stuck work | REST as today | REST v4: projects, merge requests (`/changes` or `/diffs`), pipelines, `/repository/commits/:sha/merge_requests` |
| Roles: an account's role in a repo and an owner | yes | access design roles (viewer, member = write, admin, owner) | `permission` | access levels on a **repository**: Reporter → viewer, Developer → member, Maintainer → admin, Owner → admin; on the **organization** (the top-level group): Owner → owner and organization admin, nobody else (a Maintainer of `top` is admin of its repositories only); in a **personal namespace** (`alice/repo`), the namespace's own user → owner, as a GitHub user owns their own repositories, and nobody else (owner, 2026-11-26, #3014); Guest, Planner, Minimal access and any level it doesn't know → no access (fail closed) |
| Reviews and verdict comments | yes | approvals, `Review on <SHA>` lines | reviews + comments | approvals (`approved_by`, Free tier) + notes |
| Events in | yes | everything that reacts | App webhook, HMAC signature | project webhooks with a per-hook secret token, compared in constant time through `internal/integration/sign` (a generic "shared token" check added there) |
| Merge the exact commit | yes | Mergepace merges (AGENTS.md exception) | merge with `sha` | `PUT …/merge_requests/:iid/merge` with `sha` |
| Report the merge check | yes | the merge rules check | check run | commit status `mergepace` on the head SHA |
| Require the check | optional | Setup's "Require the check" | ruleset (plan checked) | Ultimate: external status check + "Status checks must succeed"; other tiers: steps by hand only (see the questions); never claimed until tested |
| Write: labels, comments | optional, opt-in as today | task label, alerts, status issue | Issues: write | `api` scope on the connection |
| Start events | optional | launch design's start event launcher | `workflow_dispatch` | pipeline trigger on the default branch (launch design build step 10) |
| CI sign-in issuer | optional | `/api/v1/ci-login` | Actions OIDC | GitLab CI `id_tokens` |
| Prefilled new file link | optional | Setup's "open a filled-in file" | `/new/<branch>?filename=&value=` | none; Copy only |
| Sign-in | yes | access design identities | GitHub OAuth (App user token) | GitLab OAuth (`read_api`, so a person's own role in groups and repositories can be read with their own identity; refresh tokens) |

A missing optional part shows the same plain fallback everywhere ("GitLab can't do this here. Do it by hand: …" with the exact steps), never a hidden button. Every adapter runs the conformance kit plus a code-host kit (`codehosttest`): stable IDs survive a rename, a repo it can't read fails closed, roles it can't read count as no access, events with a wrong token are refused, merge with a stale SHA is refused, and a change's files over the host's limit are reported as "too many to list" (routing then treats the change as touching everything, the safe side).

### Connecting a host

The server's operator lists hosts in the server file (`hosts:`): `github` (github.com, as today), and any number of `gitlab` entries (`url`, OAuth app ID; its secret in the environment). gitlab.com is one entry. A host the operator didn't list can't be used (the access design's fixed issuers; configured hosts skip the private-address check, AGENTS.md).

**GitHub:** unchanged (install the App).

**GitLab** (GitLab has no apps that install on a group), fewest steps:
1. "Sign in with GitLab" (the access design's linked identity).
2. Setup: "Connect a GitLab group" lists the groups where the person is Maintainer or Owner (from GitLab; nothing to type). They pick one, then pick its repositories (all by default).
3. Connecting asks GitLab once more, for the `api` scope (sign-in only has `read_api`, which can't add webhooks, post the check or merge). Mergepace keeps that second authorization's refresh token, sealed, as the group's **connection**; the sign-in token is never used for it (access design "Connections": owner level = that organization, scope = the picked repositories, who may use it = admins of that organization and its maker). It adds one project webhook per repository with a secret only Mergepace knows. Done.

What the screen says before "Connect": "Mergepace will act on GitLab as you ([login]): read these repositories, add a webhook to each, post its check and, when your rules allow, merge. Use a bot account if you'd rather it wasn't you." With "Use an access token instead" folded below: a group or project access token pasted once (gitlab.com offers these on Premium and Ultimate; self-managed on every tier), stored as the connection instead.

Rules that come with it:
- **Organization = the top-level namespace.** A repository at `top/sub/repo` belongs to organization `top`: it resolves against `top`'s settings and locks, and organization admin = Owner on `top`. Subgroups are only a way to pick repositories (the connect list shows them as folders); they carry no settings. Connecting a subgroup is allowed for a Maintainer of it; its repositories still belong to `top`, and the connection may be used by its maker and by `top`'s Owners.
- **One refresh at a time.** GitLab replaces the refresh token on every use, so refreshing takes a database row lock on the connection, saves the new pair, then uses it; any copy that finds a fresh access token uses it without refreshing (scalable, more than one server copy). The call under the lock has a 10-second limit. If GitLab answered but saving failed (or the server stopped in between), the old refresh token is gone: the connection goes to the "Connect it again" state (fail closed). People's own sign-in tokens rotate the same way and use the same lock.
- A person-backed connection stops working when that person loses Maintainer on the group or their GitLab sign-in ends; repositories then show "Mergepace can't read [group] since [time]: [login] no longer has access. Connect it again." (fail closed, as #388 does for keys). Seven days' warning when GitLab tells us a token is ending.
- Every write on GitLab is audited with the Mergepace account that connected it and the connection used (access design).
- Roles for people are still read **live from GitLab with their own identity** when they act (access design), never from the connection's role.
- Webhooks are re-checked daily and re-added if removed (one audit entry, no alert unless adding fails).

### Moving GitHub behind the interface

No behaviour change for GitHub: today's tests pass unchanged, then gain the code-host kit. Order (build steps 1–4) keeps each pull request small: types first, then readers, then writers, then pages.

## 2. Trackers at the project level

The tasks design's `TaskSource` gains a level: a source can be set on a **project** (or an organization) as well as a repository, as the projects design's "Where tasks come from" setting already allows (it's in the settings table). The connection behind it follows the access design (scope = the Jira projects or JQL filter its maker picked).

```go
type TaskSource interface {
    Name() string
    Tasks(ctx context.Context, scope Scope) ([]Task, error) // Scope: one repository, or one project with its repositories
    Owns(ref string) bool
    Done(ctx context.Context, scope Scope, ref string) error
}
```

`Task` gains `Repo` (stable ID, may be empty) and `Groups []string` (the tracker's own grouping, e.g. Jira components). The adapter's `Spec` supplies the groups' noun ("component", "label") and lists them for pickers; the core never names one.

**Which repository gets a task**, first match wins:
1. The project has one repository: that one.
2. The task names one with a `Repository: <path>` line in its text (a fact field, like `Paths:`; only repositories of the same project count; anything else is ignored with a note on the task).
3. A mapping picked by someone with admin from the host on **every repository a group points to** (it decides which agents get which tasks, so it's a task-source change; access design): "Which repository gets a [tracker] issue?" lists the tracker's groups by the adapter's noun (Jira: components), each with a repository picker (pick, don't type). Stored by the group's stable ID from the tracker, so renaming a component never re-routes its tasks. Default: nothing mapped. A task in two mapped groups that point to different repositories waits (step 4).
4. Otherwise the task waits in the project's **Tasks** tab under "Needs a repository" with a picker per task (live write on the repository picked; only those repositories are offered; one choice, saved at once, audited). `next_task` never hands out a task without a repository.

`Paths:` stay relative to the task's repository. Claims stay keyed by repository plus ref. Closing refs on merge (tasks design "Ending tasks") work as today, but only from the task's own repository: a merged change in `Task.Repo` that names `PROJ-123` calls `Done` on the source that owns it; the same words in another repository's change do nothing.

Jira (#341) is built against this from the start: options as in #341, set on a project. Linear (#340) and GitLab issues (#342) follow the same shape.

## 3. Projects first

### Make a project first, then link to it (owner, 2026-11-07 12:10)

A repository, a tracker or an agent only appears in Mergepace once it's linked to a project. Nothing is grouped for you behind your back, and there's no "Not in a project" list.

**First run** (`/` with no project yet) is one guided flow, one question per screen, each with a filled main button:
1. **Where's the code?** Buttons for each host the server lists ("GitHub", "GitLab", "GitLab at acme"). Picking one signs in or installs if needed (GitHub: the App install, returning here; GitLab: "Connect a GitLab group", section 1), then lists the repositories where the person is admin with checkboxes; others Mergepace can read show as text ("Ask an admin of [repo] to add it"). Above the list, the project's name, prefilled from the first repository picked ("mobile-api"), editable in place. "Add code from another place" repeats this for a second host or organization in the same project. At least one repository; "Make the project" saves.
2. **Where's the work?** Choices from what's already known: "[Host] issues with the label agent-ready" (on by default when the host has issues), "Jira", "Linear", "Mergepace's own list", "Something else (webhook)". Picking Jira asks its site and project from Jira's own list after its sign-in (connection, access design). Can be skipped ("Decide later": agents then get nothing until a source is on, and Overview says so).
3. **Your agents.** Straight into the launch design's "Add an agent" with this project picked.

Each step saves as it goes; leaving halfway keeps the project with what's linked so far, and its Setup tab shows the next step.

**Later:** "New project" in the switcher and on the home runs the same flow. On a project, "Add repositories" and "Add a task source" run steps 1 and 2 alone. A repository already in another project shows "in [project]" in the list; picking it moves it (the projects design's move preview, "Looser:" first). The preview also says who will see it: "People with access to project Mobile app will see this repository's tasks and numbers." Moving to another project also leaves the old project's locks; that is by design, and the preview lists it as "Looser:" lines like any other.

**Repositories the host gives access to but no project links** (e.g. the GitHub App installed on "all repositories") are not shown anywhere except in step 2's list, and Mergepace does nothing with them: no hand-outs, no check runs, no merges, no stats. Webhooks for them are dropped after the installation check. Unlinking a repository whose host still requires Mergepace's check warns first: "[repo] still requires Mergepace's check on [host], so its [changes] can't merge until you remove that requirement there." with the steps.

**Without sign-in** (sign-in off or password mode, projects design "Without sign-in with GitHub"): whoever may edit repository settings today (`canEdit`) may make projects and link repositories; project settings stay read-only, as organization and project levels are today. Projects may also be listed in the server file (`projects:` with names and repository paths), which wins over the screen.

**Existing data** (testing only, may be dropped, owner 2026-11-07): the migration makes one project per organization holding its repositories, named after the organization, with their saved settings kept at the repository level.

### Projects can hold repositories from anywhere (owner, 2026-11-07 12:10)

A project is no longer inside one organization. It belongs to Mergepace (the access design's accounts and grants) and may hold repositories from several organizations and several hosts. This replaces the projects design's "a named group of repositories inside one organization" and its question "Projects that span organizations".

**Values per repository.** Settings resolve per repository with that repository's own organization: **repository › project › that repository's organization › server**, nearest that sets it wins. Everything the projects design works out "at a level" (the `@risky` list, trusted reviewers, which changes come from agents, the merge rules set, usage budgets) is worked out **per repository** along that chain, so a project with two organizations has no single parent and needs none. The project's pages show a setting once when all its repositories get the same value, otherwise per group: "From organization fabrikam (2 repositories) · From organization acme (1 repository)".

**Locks and floors from an organization bind only its own repositories.**
- A project setting that organization A locks applies to the other repositories and not to A's; the project page says so on the setting: "Locked by organization fabrikam for its 2 repositories here (mobile-api, web)."
- Against A's "only stricter" floor, a project save is **never refused for the other organizations**: it saves, and for A's repositories the projects design's combined decision applies (A's floor set joins the project's set), with a note on the setting: "For fabrikam's repositories, fabrikam's floor also applies." Whether the save is stricter is judged per repository, as the access design's "Judged on every repository below".
- The server's locks bind everything, as today. Usage budgets add up per repository chain (each level caps its own repositories); project totals count each repository once.

**Who may do what** (amends the access design; its rows that say "code host organization owner" for project changes read as below):
- Anyone signed in may make a project; they become its owner (access design role). An empty project does nothing.
- **Linking a repository** needs admin on it from its host, with the move preview.
- **Every action that the access design gives to "same as looser"** at a project (looser values, unlock, rules for agents, instructions, references, **task sources, adding or removing them included**, launchers, trusted reviewers, which changes come from agents, label, claim length, connections in use) needs **admin from the host on every repository in the project**, read fresh. Otherwise the save names the repositories where the person isn't admin and changes nothing. A repository linked later can't inherit a value nobody with a role on it approved: linking it needs its admin and shows the preview.
- Stricter changes follow the access design's grants (project admin).
- Unlinking a repository needs admin on it or on every repository of the project.

**References and connections in a project.** The access design's "same organization" rules apply per repository, never to the project as a whole:
- a `git` reference set on a project is served only to the project's repositories **in the referenced repository's own organization** (as a server-level reference to a private repository is), and only if it isn't private-to-public; the others get nothing, not even its title, and the Rules page says so to their admins ("Not sent to web: it belongs to organization acme and the reference is from fabrikam");
- adding it needs the person's own read access to it, plus "Who may do what" above (admin from the host on every repository of the project);
- a connection set on a project (Jira, Linear…) serves only the repositories its maker picked in "may serve" (access design), never public ones.

**Who sees a project.** People who can read at least one of its repositories see its page, but only the rows of repositories they can read, and totals of only those. **Tasks without a repository, task titles from trackers, and the Tasks tab's sources and mapping** show only to project grant holders and people with write on at least one of its repositories. A reader whose only access is to a public repository gets that repository's read-level answers (access design), no project rules text, no tracker tasks.

Organization pages stay (Rules, Agents, Usage, locks for the organization's own repositories) for organization admins, reached from Setup and the switcher, not from the home.

### The home: Your projects

`/` lists **projects**, problems first, with the same totals, "What to change" and state labels as Your repositories (Org.dc.html, stats design). Each project row: name, state (the worst of its repositories and its task sources), repositories ("3 repositories" or the one repository's name), where code and work live as text ("GitLab · Jira", "GitHub and GitLab · Jira"), up next count, agents working. No organization headings and no "Not in a project" (nothing is unlinked); the nudge to group goes away.

### A project's page

`/p/{project id}`; `/o/{owner}/p/{id}` redirects to it.

| Tab | What | Was |
| --- | --- | --- |
| Overview | state, needs you, changes on their way across all its repositories, up next, agents, numbers; then **Repositories** (each with its state) | project Overview tab + each repository's Overview |
| Tasks | up next from every source, "Needs a repository", where tasks come from (its sources and the mapping) | repository Rules › "Where tasks come from" + Up next |
| Rules | as the projects design | same |
| Agents | as the projects design | same |
| Usage | as the projects design | same |
| Setup | the project's checklist: host connected, tracker connected, each repository's checks rolled up ("2 of 3 repositories ready") | repository Setup |

A **one-repository project** shows the repository directly: the Overview is the repository's Overview, and Rules/Agents/Setup are the repository's own (one level, no "From project" markers unless the project sets something). There's no extra click for people with one repository.

A repository in a bigger project opens at `/p/{project id}/r/{repo path}` with today's repository tabs (Overview, Rules, Agents, Setup) and the path above its name: "Project Mobile app › mobile-api". `/r/{owner}/{name}` redirects there; the API and MCP keep their repository routes (`repo` stays a repository, by path or ID).

The switcher (Menus.dc.html) lists projects first, each with its repositories; search finds both.

### Mockups

Org.dc.html, Levels.dc.html and Menus.dc.html keep their wording; this section changes what they group by. New example states, added when the screens are built (the UI build issues name them): Org.dc.html `home_projects` (projects list, mixed hosts, one-repository projects), `new_project` (the three-step flow), `project_tasks` (Tasks tab with "Needs a repository" and the Jira mapping), Setup.dc.html `gitlab_connect` and `connection_lost`.

## Any host, any tracker: how we keep it true (owner, 2026-11-07 12:47)

GitLab and Jira are the first examples, not the target. The core must work the same for any git host (Bitbucket, Gitea/Forgejo, Azure DevOps, a self-hosted git with a small API…) and any task tracker (Linear, GitHub Projects, Asana, Trello, ClickUp, Notion, Shortcut, a spreadsheet through the webhook…).

**What every adapter maps to, and what happens when a vendor can't do it.** The core works from capabilities, never from a vendor name:

| Capability | If the host or tracker has it | If it doesn't |
| --- | --- | --- |
| Code host: events in (webhooks) | react at once | poll on the shared client's schedule (spread per repository), with "Updates every [N] minutes" on Overview |
| Code host: reviews / approvals | counted as today | only verdict comments from accounts with write count; a rule needing approvals says "[host] has no approvals; Mergepace counts 'Review on' comments" |
| Code host: merge an exact commit | Mergepace merges | Mergepace says "may merge" and a person or agent merges; Mergepace itself never merges without the SHA check |
| Code host: report a check / require it | as section 1 | steps by hand; `can_merge` still decides for agents |
| Code host: roles | read live | anything unreadable counts as no access (fail closed) |
| Code host: org / group namespace | organization level | one organization per host entry in the server file, named after it; its admins are named in the file (on a host with no sign-in they act only through the server file), so two people connecting the same repository never put it in two organizations |
| Tracker: groups (components, labels, lists, teams, sections) | the mapping in section 2 | `Repository:` line or "Needs a repository" only |
| Tracker: a "done" state it can set | `Done` moves it | Mergepace records it as done (by source and ref) and never hands it out again; the tracker is left as is, with one plain log line |
| Tracker: priority | mapped to 0–3 by the adapter | 0 |
| Tracker: a "blocked by" link (2026-12-23) | read beside the `After:` line, where the list already carries it; a task waits for every ref in either | the `After:` line only |
| Tracker: creating a task (2026-12-23) | Mergepace writes the planner's tasks there, where an admin picked it (tasks design, "One task format") | it isn't offered as a place; the planner writes them itself |
| Tracker: webhooks | refresh at once | read on the 60-second cache |
| Sign-in (OAuth / OIDC) | "Sign in with [name]" and linked identities | connection by a pasted token in the server file only; nobody's role there can be read, so its repositories work as in "Without sign-in" (section 3): projects and links from the server file, levels read-only, repository settings by `canEdit` |

**Rules for builders and reviewers** (blocking in review, as AGENTS.md "Agnostic"):
- No vendor name, vendor type or vendor noun outside `internal/codehost/<kind>`, `internal/route/sources/<kind>` and their docs pages. Screens get every noun ("merge request", "component", "issue") from the adapter's `Spec`.
- No `if kind == …` or `switch` on a vendor anywhere in the core; differences are capabilities the adapter declares in its `Spec`.
- Every fact field (`Paths:`, `After:`, `Repository:`, verdict lines, closing refs) is parsed by shared code from plain text, so it works the same in any tracker's or host's text.
- Refs: each adapter declares its ref pattern (`#12`, `!12`, `PROJ-123`, `ENG-42`, a URL); the tasks design's "never shared" rule is judged **per repository** (claims are keyed by repository plus ref): two sources may both use `#12` in a project as long as they never feed the same repository; a source whose refs would overlap another's in one repository is refused at save, naming both.

**Proof in tests, not only in words.**
- A third, made-up host (`codehosttest.Fake`, no webhooks, no approvals, no check) and a made-up tracker (`sourcetest.Fake`, no groups, no done state, no priority) run the whole flow in the core's tests: make a project, link repositories, hand out a task, open a change, decide, merge or say "may merge". If the core needs a change to pass with them, the change goes in the interface, not in a vendor branch.
- The code-host kit and the task-source kit run against every adapter: GitHub, GitLab, Jira, the built-in list, and each new one.
- A lint test fails the build if a vendor name appears in a core package (a fixed list of names, extended with each adapter).

**Adding one later** = one adapter package, its `Spec` (capabilities, nouns, ref pattern, options, secrets), its fake for the kit, one docs page. No change to pages, rules, routing or storage.

## Without git: door open, not built (owner, 2026-11-07 12:24–12:55)

the owner asked whether agents used for other work (no git) could use Mergepace. Decided: **git stays the core** (file claims, pace against CI, main kept green, safe merges are what set Mergepace apart); the interfaces must not close the door; the non-git path is built only when users ask (Roadmap "Later").

What the build steps above must keep possible, so no later rewrite is needed:
- **A project may have zero repositories.** Nothing in the project, task or access code assumes at least one; a project with none simply has no code host rows (its Setup says "No code linked. Add repositories to let agents change code.").
- **A task's repository is optional in the types.** `Task.Repo` may stay empty for good on a task whose source marks it "no code" (a capability, unused today); claims are keyed by project plus ref when there is no repository. Today `next_task` still never hands out a task without a repository (section 2).
- **"Result" is the general word in the core; a change (pull request, merge request) is one kind of result.** The merge decision (`mergerule`, `approvals`) takes a result with: who made it, what it touches (files, or nothing), its checks (CI, or none) and its reviews. Later kinds (a link, a file, a document from a doc source) plug in as adapters; "may merge" becomes "may be accepted" for them, under the same rules (reviewer agent, people, or automatic).
- No new screens or settings for this now.

## Other designs this amends

- **access**: the project rows above (task sources and every "same as looser" action need admin on every repository of the project); "Same organization" read per repository.
- **projects**: projects aren't inside an organization; no "Not in a project"; references per repository (above).
- **stats** and **usage**: "Not in a project" goes away; an organization's "By project" groups count only that organization's repositories; project totals count each repository once and only what the viewer can read.
- **tasks**: scope, `Task.Repo`, `Task.Groups`; `Done` only from the task's own repository.
- **ui**: projects-first pages and routes.

## Agnostic and safe

- Nothing outside `internal/codehost/<kind>` names a host; pages get nouns, links and fallbacks from the adapter (reviewers treat a host name in the core as blocking).
- A host or tracker Mergepace can't read fails closed: no hand-outs from it, no merges, a plain line on Overview and Setup.
- Outside text (merge request titles and bodies, notes, Jira descriptions) is data, as today (tasks design "Untrusted text"). Only the fact fields listed (`Paths:`, `After:`, `Repository:`, verdict lines from accounts with write access) count.
- The `Repository:` line can only pick a repository of the same project, never widen what a task reaches.
- Connections never serve repositories outside their scope (access design).
- Scalable: webhooks first; reads paced per connection by the shared client's rate limits; daily webhook re-checks spread over the day per repository.

## Tests (fixed data, no real hosts)

- GitHub: all existing tests pass unchanged through the interface; the code-host kit passes.
- GitLab fake (httptest): connect a group, list repos, MR with files, pipeline red then green, approvals, a merge with a stale SHA refused, a wrong webhook token refused, Developer = member and Reporter = viewer, a connection whose maker lost Maintainer stops and the repositories say so.
- Jira at a project of three repositories: an issue with `Repository:` goes there; one with a mapped component goes there; one with neither waits in "Needs a repository"; picking one hands it out; a `Repository:` naming another project's repository is ignored with a note.
- GitLab: `top/sub/repo` resolves against `top`; Guest and an unknown level get no access; two copies refreshing at once keep one working token.
- Mixed project: a `git` reference from fabrikam reaches only fabrikam's repositories; adding a task source is refused for someone not admin on every repository; a public repository's reader sees no Jira tasks; without sign-in, `canEdit` may make a project and link repositories; an organization's floor applies to its repositories only and never refuses the project save.
- Projects first: a repository no project links gets no hand-outs, checks or merges; linking it shows the move preview; a project with a GitHub and a GitLab repository resolves each against its own organization; an organization lock applies only to its own repositories in a mixed project; a looser project change is refused when the person isn't admin on every repository; `/r/...` redirects; a one-repository project shows the repository's tabs.

## Questions

1. **Requiring the check on GitLab below Ultimate.** A failed commit status may block merging when the project requires pipelines to succeed; this needs a live test on gitlab.com Free before Setup offers it. Until then: steps by hand, and Mergepace merging (which checks its own rules) is the safe path.
2. **Bitbucket, Gitea/Forgejo, Azure DevOps:** one adapter each, when someone asks.

## Build order (each with tests)

1. `internal/codehost`: neutral types, `Host` interface with declared capabilities, area `code_host`, code-host kit, the made-up `codehosttest.Fake` host and the vendor-name lint test; GitHub adapter wraps today's clients. No behaviour change. (strong)
2. Core readers (`route`, `pace`, `stats`, `stuck`, `replay`, `dispatch`) move to the neutral types; `route.Source` returns them. (strong)
3. Core writers (merge, check report, labels, comments, approvals, webhooks in) through the adapter. (strong, two reviewers)
4. Pages, MCP and API text take nouns, links and fallbacks from the adapter; "Open on [host]". 
5. Server file `hosts:`; host config ID in stored keys (with #389, #390).
6. GitLab adapter, read side + roles + webhooks in. (strong, two reviewers)
7. GitLab sign-in (identity on the access design's accounts).
8. Connect a GitLab group (person-backed connection, access token option, webhooks added and re-checked, connection lost state). (strong, two reviewers)
9. GitLab write side: merge with SHA, commit status check, labels/notes opt-in. (strong, two reviewers)
10. `TaskSource` scope (repository or project), `Task.Repo`, `Task.Groups`, declared capabilities, the repository rule, "Needs a repository", the made-up `sourcetest.Fake` tracker. (strong)
11. Jira on a project (#341 updated to this).
12. Projects own repositories from anywhere: project no longer under an organization, per-repository resolution with each repository's own organization, the access rules above, unlinked repositories ignored, the migration. (strong, two reviewers)
13. "New project" flow (code with the name, work, agents), "Add repositories", "Add a task source".
14. Your projects home, `/p/{id}` pages, Tasks tab, one-repository projects, redirects, switcher; mockup states above.
15. Docs: `docs/hosts/gitlab.md`, `docs/tasks/jira.md`, user guide pages (#647).

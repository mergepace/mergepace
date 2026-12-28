# Who you are and what you may do (design, 2026-11-01)

> Amended by docs/design/recovery/README.md (2026-12-19): a new kind of connection, a model key (`model` area), and agent keys for agents the hosted service runs. Where they differ, that file wins.

> **Amended 2026-11-28** (owner; docs/design/orgs): the organization level is made in Mergepace. Its roles come from its maker (Owner), owners of its linked code accounts (Owner, from the host), write or read on its repositories (Member, Viewer) and grants. "Code host organization owner" for organization changes reads "admin from its host on every repository it applies to". Connections' owner level and the "same organization" rules use the Mergepace organization.

Owner request (owner, 2026-11-01 11:01): "If orgs and people will be able to connect other external sources, we can't just validate on GitHub." Also asked the same morning: single sign-on (Microsoft Entra, Active Directory, Google, Okta).

> **Amended 2026-11-07** (docs/design/hosts, "Projects can hold repositories from anywhere"): a project may hold repositories from several organizations and hosts. Where this file says "code host organization owner" for project changes, read "admin from the host on every repository in the project"; adding or removing a project's task sources needs the same. "Same organization" rules apply per repository. GitLab roles map in the GitLab adapter.

## Problem

Today every "who may" question is answered by asking GitHub:
- you are a GitHub account (or "whoever knows the web password");
- you may see a repository if your GitHub token can open it;
- you may change its settings if GitHub says you're its admin;
- the designed organization and project levels use GitHub organization owners.

That stops working once other sources come in:
1. **People without a code host role.** A product manager who owns the company's Jira or Notion, or a company whose people sign in with Microsoft Entra, Google or Okta, has no way in.
2. **The code host can't vouch for data that isn't on it.** Being a repository admin on GitHub says nothing about which Notion pages, Jira projects, Google Docs or other organizations' repositories you may read. Mergepace reads those with its own access (the App, a shared key), so without limits it becomes a **confused deputy**: it reads for you what you couldn't read yourself.
3. **Identity is a GitHub login string** in stored data (tokens, leases, events). A second code host or a company sign-in has nowhere to go, and logins can be renamed and reused.

The access review (2026-11-01) also found bugs in what's built; they're fixed separately (#384–#390) and this design assumes them.

## Who has it

- A company that signs in with its own identity provider and must remove access in one place when someone leaves.
- An organization that connects Jira, Linear, Notion, Google Docs or Confluence once and must be sure each repository only reaches what it was given.
- A hosted Mergepace server with many organizations, where nothing may cross between them.

## In and out of scope

In:
- Mergepace accounts with linked identities (code hosts and identity providers).
- Sign-in with an identity provider over OIDC (Google, Microsoft Entra, Okta, any OIDC provider). Active Directory through Entra (Entra Connect) or AD FS, which both speak OIDC.
- Roles per level (server › organization › project › repository) from the code host or from grants to people and identity provider groups.
- Connections: credentials with an owner level, a scope and an audience, for every integration (task sources, doc sources, notifiers, launchers, usage reporters, future code hosts and CI).
- Agents' credentials, sessions, sign-out everywhere, audit.

Out (v1):
- SAML (v2: same accounts and grants, another identity adapter).
- SCIM provisioning (v2; v1 removes access when the person next signs in or their session ends, and an admin can end sessions now).
- Per-person sign-in to outside tools (OAuth on behalf of each person) for doc and task sources (v2; v1 uses connection scopes).
- Direct LDAP to an on-premises Active Directory (not on a hosted server: it would need a network path into the company; maybe later for self-hosters).
- Custom roles.
- AI on Mergepace's side: every check is a fixed rule.

Success measure:
- A person who signs in with a company's Entra and is in its "Mergepace admins" group can manage the organization's connections and make its rules stricter without being a GitHub organization owner. Nothing that can loosen merging or steer agents is open to them without a code host role.
- Nobody can read through Mergepace a document or repository they couldn't be given.
- Removing someone from the identity provider stops what their group grants allow for **writes** within 1 hour (reads within the session's life, at most 12 hours), or everything at once when an Owner stops them. Their agent keys and code host roles end when the code host removes them (#388); approvals through a repository-owned key they made stop at once, and the rest of that key ends at most 7 days later unless another admin replaces it with a new secret.

## Words on screen

- **Account**: you in Mergepace. "Signed in as Alex (GitHub octo-owner, fabrikam.ca)".
- **Sign-in methods**: "GitHub", "GitLab", "Your company (Microsoft Entra)", "Google". Never "OIDC" or "IdP" on screen.
- **Role**: Owner, Admin, Member, Viewer.
- **Connection**: "Jira for fabrikam", "Notion: Engineering space". Its scope reads "Can reach: projects MOB, WEB".
- **People** tab: who has which role at this level and why ("from GitHub: repository admin", "granted by Alex", "from group Engineering in Entra").

## Three questions, answered separately

### 1. Who are you? Accounts and identities

- An **account** has a stable Mergepace ID. Everything stored about a person (tokens, leases, approvals, events, grants) keeps the account ID; names are only for display (#390 does the code host ID part first).
- An account has **linked identities**: code host accounts (GitHub today; GitLab when it is a code host adapter) and identity provider accounts. Each identity is keyed by `(provider config ID, verified issuer, stable subject ID)`; for Entra that is the tenant ID and the object ID. Never an email or a login. An identity already linked to another account can't be linked again (unlink it there first).
- **First sign-in** with any method makes an account, except the second sign-in of a linking flow, which never makes one.
- **Moving a lone identity.** If the identity being linked is the only identity of another account, and that account has no grants given to it, no agent keys, no approvals and no connections it added, the confirmation screen offers "Move it here: your other Mergepace account (made <date>) will be deleted". Otherwise: "This sign-in belongs to another Mergepace account that has keys or grants. Sign in with it and unlink it there first." Someone who first used "Sign in with your company" doesn't need a move: they link their GitHub account to that account directly (next point).
- **Company-only accounts** (only an organization's provider on them) may do exactly two things with a fresh sign-in (under 10 minutes, this session) through that provider: **link their first code host identity**, with the code host sign-in completed in the same linking flow (proof from both sides, below), and only when the account has no grants outside that organization and its projects and repositories (otherwise an Owner of that other level removes them first; grants are never carried by a link or a move), and **delete the account** when it has no agent keys, approvals or connections it added (grants given to it are removed with it, audited). Nothing else: no unlinking, moving or "Sign out everywhere" through the provider alone. Any other account can delete itself from the account page at any time: its keys are cancelled and its connections removed (trust design, section 13).
- **Linking and unlinking** need a sign-in less than 10 minutes old, in this session, through a **code host** or a **server-level** method already on the account, never an organization's provider (except as in "Company-only accounts" above) ("Sign in again with GitHub to change sign-in methods"). The same holds for moving an identity, deleting the account and "Sign out everywhere". Linking and unlinking are audited, and show a notice on the next sign-in ("Microsoft Entra ana@fabrikam.ca was linked on <date>. Not you? Unlink it and sign out everywhere."). An account holds at most 10 identities.
- **Linking** a second identity needs proof from both sides, and can't be started by another site:
  - only from "Link another" on the account page: a same-origin POST, with a one-time state bound to the current session;
  - the person then signs in with the second method, and returns to a confirmation screen ("Link Microsoft Entra account ana@fabrikam.ca (tenant fabrikam) to your Mergepace account?") that needs a same-origin POST;
  - a sign-in that comes back without that state, or for a session that didn't start it, signs in or fails. It never links;
  - never by matching emails, even verified ones.
- **Which identity a session acts with.** A session signed in through an identity provider has that provider's grants. It acts on code (anything needing a code host role, below) only after the person has also signed in through that code host **in this same session**. A linked code host identity alone isn't enough, so a stolen or forged company sign-in never carries GitHub powers.
- **An organization's provider vouches only for that organization.** A session signed in only through organization A's provider carries only grants at A and its projects and repositories. Grants at another organization B apply only when the same session also has a code host sign-in or B's own provider. So whoever controls A's provider (its administrators, or a code host owner who points its issuer at a server they run) can never act at B or change the account's sign-in methods (except as in "Company-only accounts" above, which allows nothing at B).
- **Identity providers are integrations** on the shared base (`integration.Spec`, `Area: identity`), registered like any other adapter. OIDC is one adapter configured per provider (issuer URL, client ID, secret, allowed tenants or domains, group claim). Nothing outside it names Entra, Google or Okta.
- Where they're set up:
  - **server level** (`.mergepace.yml`, by whoever runs the server): sign-in methods offered to everyone, for example "Sign in with Google";
  - **organization level**: "Your company" sign-in for that organization's people. Setting it up or changing its issuer, tenant or client needs a **code host** organization owner (not a grant). Changing the issuer or tenant ends every grant that came through the old one.
- **Entra details** handled in the adapter:
  - the token's issuer is checked against the tenants the organization allowed (one multi-tenant app serves many companies);
  - when Entra leaves groups out of the token (people in more than about 200 groups), the adapter reads them from Microsoft Graph with the sign-in's own token.
- **Group claims count only from the organization's own provider.** Groups from a server-level sign-in method never match a grant, and a group grant names the organization's provider config, the tenant and the group's stable ID (shown with its display name).
- **An organization can require its sign-in** ("Members of fabrikam sign in with Microsoft Entra"). A person whose role at that organization comes from a grant must have a live session from that provider to use it. Their code host identity is still needed for anything about code (below). GitHub's own organization single sign-on keeps applying to their GitHub token (#378).

### 2. What may you do in Mergepace? Roles

Four roles per level, each including the ones below it: **Viewer**, **Member**, **Admin**, **Owner**.

A role comes from one of two places:
- **The code host** (default, read live as today, account IDs compared):

  | Code host role | Mergepace role |
  |---|---|
  | repository admin | repository Admin |
  | repository write or maintain | repository Member |
  | repository read or triage | repository Viewer |
  | organization owner | organization Owner |

  GitLab and others map their roles in their adapter.
- **A grant** at an organization or a project, to a code host account or to a group of the organization's own provider. Made by an Admin (Member and Viewer) or an Owner (any role) of that level. Grants are made by naming a code host login or a group, or by an invite link that the person accepts while signed in ("Invite links" below). A grant to a login stores the code host and its stable user ID, resolved when it's made; a later rename doesn't move it. There is no directory of accounts across organizations.

**Invite links.** An invite link is a credential, so: it carries one role at one level, fixed when it's made (Viewer, Member or Admin; only an Owner makes an Admin link; never Owner: Owner is granted to a named login or group only); its token has at least 128 random bits; accepting is one update that succeeds only if the link is unused, not withdrawn and not expired; when the organization requires its sign-in, accepting needs it; it works once, for the first person who accepts it while signed in; it expires after 7 days; it's stored only as a hash (the link is shown once to the person who made it); an Admin or Owner of the level can withdraw it from the People tab; at most 20 open invites per level; accepting is a same-origin POST from a signed-in page; making, accepting and withdrawing are audited.

**What each source allows.** Grants can't steer agents or merges; only code host roles can:

| Action | With a grant (at the level or above) | Needs a code host role |
|---|---|---|
| See the level's pages, settings (read-only), stats, board | Viewer | |
| Pause agents | Member | |
| For settings **with a stricter direction** only (merge rules, limits, budgets and the like): make the setting stricter, add a lock, add a floor, "Use the [parent] value", restore an earlier version, but only when no repository below gets looser (see "Judged on every repository below") | Admin | |
| Add, test **connections** not yet in use; set the first secret of a connection that has never been in use and never had a secret revoked | Admin (scope widened or opened to lower levels: Owner) | |
| "Revoke the secret" of any connection (emergency: stops everything using it, audited, shown on the Rules screen) | Admin | |
| Grant and remove Member and Viewer / Admin and Owner | Admin / Owner | |
| End someone's grants at this level | Owner | |
| Make a setting **looser** (also a lock, "Use the [parent] value" or a restore that loosens any repository below), unlock, remove a floor | | repository level: Admin on the repository; organization and project level: code host organization owner (as the projects design) |
| **Every** action (change the value, lock, unlock, "Use the [parent] value", restore) on rules for agents, instructions, references, task sources, launchers, trusted reviewers, which pull requests come from agents | | same as looser |
| **Every** action, as in the row above, on settings with no stricter direction (label, claim length). A lock on any of these replaces lower levels' values (projects design, "Values below a lock"), so it steers agents and is never a grant action | | same as looser |
| Change the secret or account behind a connection **in use** (by a reference, task source, launcher, notifier or usage reporter), including setting a new secret after "Revoke the secret" on a connection that was in use when it was revoked; narrow or widen its scope, audience or "may serve" (widening sends content or tasks to new repositories); remove it | | same as looser |
| Resume agents | | write on the repository |
| Take work, make agent keys, approve through Mergepace, anything the merge decision counts | | **live** write on the repository |
| Set up or change the organization's sign-in method | | code host organization owner |

Rules:
- **Roles reach down the levels** for what grants allow: an organization Admin by grant may make every project and repository stricter and manage their connections. Code host roles are always checked per repository.
- **Judged on every repository below.** Whether a change is stricter is decided on the effective value of every repository the level covers, not on the level's own value: a lock hides lower values ("Values below a lock" in the projects design), so locking an organization value that is looser than one repository's own makes that repository looser. If any repository would get looser, the change needs the code host role in the "looser" row, and the preview says which: "Locking this makes 2 repositories looser: api (1 to 4 agents → 1 to 6)."
- **Stricter only when sure, for grants.** For a grant holder, a change counts as stricter only when the comparison is **exact** on every repository below: the three questions of merge rules, or the setting's own order in the projects design's table. Anything the projects design marks "may be looser" (hand-written Advanced merge rules, "refuse only when sure") needs the code host role in the "looser" row: "Mergepace can't tell whether these rules are stricter. Only an owner of fabrikam on GitHub can save them." Code host admins keep the projects design's warning-only behaviour.
- **Organization and project changes needing a code host role** need the code host organization owner, so a repository added to the project later can't inherit a value nobody with a role on it approved. Otherwise: "Only an owner of fabrikam on GitHub can make this change."
- **Grants don't show code.** Mergepace doesn't show code contents. A grant shows Mergepace's own pages for repositories at that level (settings, stats, task titles), which the Owner who grants it chose to share. Grants never reveal references or connection contents beyond section 3's rules.
- **Fresh on every write.**
  - Code host roles are read again on every write (#387).
  - A write that relies on a **group** grant needs a sign-in with that provider less than 1 hour old. Otherwise: "Sign in again with Microsoft Entra to make this change." Groups are read again at that sign-in.
  - Account grants are read from the database on every write.
  - Reads may use a 5-minute cache.
- **Grants never apply through agents or the connector.** Agent keys and connector sessions only ever carry code host roles. "Write" for references, agent keys and approvals always means live code host write; a grant never counts (Usage's wider meaning below is for seeing usage only).
- **Pausing with a grant** (Member) is a change to the projects design, which today asks for write on the repository (listed under "Changes to other designs"). Pausing only ever slows work, so it's safe to open.
- **The server's floor still wins**, and nothing here can loosen a lock without the code host role above.
- **Without sign-in** (password mode, or local without a password): there are no accounts and no grants. Organization and project editing stay off (projects design). Repository settings stay editable as `canEdit` allows today. **Connections can't be added or widened on screen**: they come only from the server's file (`.mergepace.yml`). **Removing** a connection or revoking its secret is always allowed to whoever may edit the repository, so a leaked secret can always be removed.

### 3. What may Mergepace read or write for you elsewhere? Connections

A **connection** is a credential Mergepace uses with an outside service:
- an API key;
- a service account;
- a GitLab token;
- a webhook secret;
- later, a person's own sign-in.

Each one has:
- an **owner level** (organization, project or repository; the server's are in its file);
- a **scope**: what it may reach in that service (Jira projects, Linear teams, Notion pages, Drive folders, Confluence spaces, repositories), declared by the integration's `Spec` as scope options and set by whoever adds it;
- an **audience**: who may **use** it, meaning name it in a reference, a task source, a notifier or a launcher. Default: Admins of its owner level only. An Owner of that level may open it to Admins of its projects or repositories;
- **may serve**: the repositories that may receive what it reads, listed by name (default: none until the person adding it picks them). A repository added later isn't served until someone picks it. Public repositories can't be picked.

Rules:
- **Inside the scope only.** Every read and write through the shared client checks the address against the scope, whatever a level names. Outside: refused, with "Jira for fabrikam can't reach project FIN. An owner of fabrikam can widen it."
- **The person's own access, where the service can say.** Adding a reference, a task source or anything that reads a named thing checks, at save, that the person could read it themselves:
  - code hosts: always (their own token, fresh);
  - other services: when the person has linked their own sign-in to that service (v2); until then the scope is the limit.
- **Same organization for code host addresses.** A repository named in a reference or a task source must be in the level's own organization. The server level may name a public repository of any organization; a private one is served only to repositories of its own organization (projects design, "Who may read what").
- **Private never reaches public.** Content read with a connection's credential, or from a private repository, is never served to agents or people of a public repository.
- **Agents get no more than their repository's connections reach**, and only with write access (agent keys need write, #384).
- **Re-checked when things change** (one list, also used by the projects design's references):
  - the pin moves;
  - the scope, the audience or "may serve" narrows;
  - a referenced repository leaves the organization or turns private;
  - the repository it's set on or served for moves to another organization (it also leaves the old organization's connections' "may serve" lists);
  - a serving repository turns public;
  - the person who added it loses access to what it names.

  A failed check stops serving and shows on the level's Rules screen. It never falls back to old text.
- **Writes back** (closing a Jira issue, a Linear status, a comment) go through the same scope, and the audit names who or what caused them: account or agent key, plus the connection.
- **Secrets**: sealed as today, never shown again. For a hosted server, each organization gets a **random key**, stored wrapped by a wrapping key derived from the server key (HKDF, its own label), never `MERGEPACE_TOKEN_KEY` itself. Deleting it destroys that organization's secrets on their own, and rotating the server key re-wraps only those keys, under an advisory lock so two copies never re-seal at once.
- **Rules text and public repositories.** On a public repository, `can_merge` and other read-level answers carry rules from the server and the repository only. Organization and project rules for agents and every reference (public ones too) go only to callers with live code host write. Private references are never served to a public repository at all, not even as titles.
- **Pages of public repositories follow the same rule.** Anyone who reaches a public repository's pages, or its organization's or project's pages through it, with read only (today's `canSee` / `visible` in `internal/web/server.go`, `permission` in `internal/web/mcp.go`) sees the server's and the repository's rules for agents and no references. Organization and project rules for agents show as "From organization fabrikam (not shown)", without their text. A merge decision made by an organization or project merge rule is explained by outcome and level only ("Needs 1 reviewer agent: a rule from organization fabrikam"), not by the rule's lines. People with live code host write on that repository see it all.

## Agents

Agents act for a repository, never as a person, and hold no Mergepace role.
- **Agent keys** need live write to make (#384). Each key belongs to the person who made it and its repository, and stops working when that person loses write there (#388).
- **Repository-owned keys**, made by a code host Admin, give the repository a short grace when their maker leaves and are listed apart. They still record who made them and show "Made by Ana, who no longer has access: replace it" when that person leaves. **Approvals through any key, repository-owned ones included, stop counting at once when its maker loses write** on the repository #384 checks the maker's write only when an approval comes in; **the merge decision also re-checks it**: each stored key approval's maker, and the account behind each connector approval, is checked for live write with the same `writer` lookup used for code host reviews (`reviewerTally` in `internal/web/merge.go`), and approvals that fail are dropped. This is new work, in #388. **When the maker loses admin, the rest of the key** (tasks, `next_task`, `get_reference`) **stops after a 7-day grace**, unless another admin replaces it first. **Renewing or replacing always issues a new secret**, shown once to the admin who does it, who becomes the key's maker; the old secret stops at once. Keys end after 90 days unless renewed this way. So nobody removed from the code host keeps a working key for more than 7 days.
- Approvals through a key count as one reviewer per key, in the group of the key's maker (docs/merge-rules.md: the maker approving on the code host plus the maker's key is still 1). The agent name sent with them never joins an account.
- **Connector sessions** (the MCP sign-in) belong to an account and are kept in the database. Approving a connector needs a web session with a **live code host sign-in in that same session**; the connector session is bound to that code host identity and acts only with its roles. A session signed in only through a company provider can't approve one ("Sign in with GitHub to connect an agent."). They end when the account's sessions end, and they last at most 30 days without a new sign-in (90 today). `Verify` in `internal/oauth` checks the session row on every request, so a revoked session stops at once. Today's rule that accepts unknown grants issued before a restart (`started` in `internal/oauth`) goes away, so "Sign out everywhere" survives restarts.

## Sessions

- Kept in the database (a hash of the session ID, never the ID or a provider token in clear), so a restart doesn't sign everyone out and more than one server copy works (AGENTS.md "Scalable").
- **Lifetime**: a session ends at `min(sign-in time + 12 h, the code host token's expiry)`, or after 2 hours without a request, whichever comes first. Nothing refreshes GitHub user tokens today, so a GitHub sign-in's 8-hour token ends the session; refreshing it is a later step. A company provider's token expiry doesn't end the session, but group grants need that provider's sign-in to be less than 1 hour old for writes (above).
- **Pending sign-ins** (the one-time state of a sign-in or link in progress) live in a signed cookie, expire after 10 minutes (30 for signing in with GitHub or linking it), and are bound to the session that started them.
- **"Sign out everywhere"** on the account page ends web sessions, connector sessions and the person's pending sign-ins.
- **Stopping someone at a level.** An Owner can "Stop Ana's grants at fabrikam": her group grants there stop applying at once until she next signs in through fabrikam's provider (and stay off if the grant was removed); her account grants there are removed (to restore them, grant again). The stop is stored in `grant_stops` (Data), so a restart or a second server copy keeps it: group grants at that level apply only to sign-ins after the stop's time. It doesn't touch her sessions or grants elsewhere. For code host roles, removing the person on the code host is the way, and Mergepace notices it on the next check.

## Screens

- **Sign-in page**: "Sign in with GitHub" (and the other server-level methods), plus "Sign in with your company". That one asks for the organization's name and goes to its provider. (Email-domain routing needs domain checks: later.)
- **Account page**: linked identities (Link another, Unlink when more than one remains), sessions with where and when, "Sign out everywhere".
- **People tab** on organizations and projects (next to Overview · Projects · Rules · Agents · Usage), and a People section in a repository's Agents tab:
  - who has which role and why;
  - Grant (a code host login, an invite link, or a group of the organization's own provider);
  - remove a grant;
  - "Members sign in with …" for Owners.

  Read-only for others. Code host roles are listed with "change on GitHub ↗".
- **Connections** section on each level's Rules tab:
  - each connection's name, service, scope, audience, "may serve", health, when it was last used and by what;
  - Add, Change scope, Test, Remove.

  Secrets are shown once when made.
- Every refusal says who can do it ("Ask an Owner of fabrikam: Alex").

## Data

- `accounts (id, display_name, created)`.
- `identities (account_id, provider_config, issuer, subject, display, linked_at)`, unique on `(provider_config, issuer, subject)` (for Entra, issuer = tenant). At most 10 per account.
- `grant_stops (level, level_id, account_id, by, at)`: one row per stopped person and level (the latest wins); group grants there apply only to sign-ins whose time is after `at`. At most 1,000 per level (oldest first out once older than every live session).
- `grants (level, level_id, grantee_kind account|group, grantee (account ID, or group ID), code_host, code_host_user_id, provider_config, tenant, role, by, at)`. At most 200 per level.
- `sessions (hash, account_id, kind web|connector, bound_identity (connector: the code host identity it was approved with), sealed_code_host_token, expires, idle_until, created)`, at most 20 live sessions per account (oldest ended first).
- `session_signins (session_hash, identity_id, provider_config, signed_in_at, groups)`: one row per sign-in in that session, so "also signed in through the code host in this same session", each provider's sign-in time for the 1-hour group rule, and the groups are all recorded, and any server copy can run the person's own code host checks with the sealed token. Groups kept: only those that appear in some grant of that provider (at most 50).
- `invites (id, level, level_id, role, token_hash, by, created, expires, used_by, used_at, withdrawn_at)`: see "Invite links". At most 20 open invites per level.
- `connections (id, level, level_id, integration, scope jsonb, audience, may_serve, sealed_secret, added_by, at)`: #346's store with these columns. At most 50 connections per level, 200 entries in a scope, 500 repositories in "may serve".
- Audit (the projects design's audit table): grants, connections, sign-in method changes, grants stopped. Reads and writes through connections go to a separate read log, kept 90 days, at most 100,000 rows per organization (oldest first out).
- Every row about a repository uses `(host, repo_id)` (#389).

## Agnostic

Code hosts and identity providers are adapters. The core asks one interface:

`Access.Can(ctx, who, action, level) (bool, why)`

Its sources are the code host adapter (roles), the grant store and the session's provider groups. It replaces today's `permission`, `canEdit` and `need`. It fails closed, and `why` tells "the code host didn't answer: try again in a minute" apart from "you don't have this role". No vendor names outside adapters.

## Tests (fixed data, no real providers)

- Linking needs both sign-ins; matching emails never link.
- Entra: a token from a tenant the organization didn't allow is refused; a token with too many groups falls back to the Graph read.
- A grant allows stricter changes and new connections, but not looser changes, rules, references, task sources, launchers, resume, agent keys or approvals.
- A grant Admin's lock that would make one repository below looser is refused; the same lock when every repository is already as strict is allowed. Same for "Use the [parent] value" and restore.
- A grant Admin can't change the secret of, narrow or remove a connection in use, but can revoke its secret; revoking stops what used it and shows on the Rules screen.
- After a revoke, a grant Admin can't set the new secret of a connection that was in use; a code host role can.
- A company-only account links its first GitHub identity through its provider when it has grants only in that organization; with a grant at another organization the link is refused until that grant is removed; it can delete itself (no keys, approvals or connections) and nothing else through the provider.
- A project change needing a code host role is refused for an admin of every repository in it who isn't the code host organization owner.
- A connector can't be approved from a session signed in only through a company provider; a connector session acts only with the code host identity it was approved with.
- Linking: the second sign-in never makes an account; a lone identity on an empty account moves after confirmation; one on an account with keys or grants is refused; linking needs a recent sign-in.
- A second server copy runs the person's code host checks from the sealed token in the session row.
- Linking: a link started from another site, or returned without the session's state, never links; an identity already on another account can't be linked.
- A company sign-in session can't act on code until the person signs in through the code host in that session.
- Groups from a server-level provider or another tenant never match a grant.
- Group grant ends when the group leaves the session.
- A required sign-in method: without that provider's session, the grant doesn't apply.
- Connection scope: reads and writes outside it are refused; a narrowed scope stops serving.
- Private content isn't served to a public repository.
- Sessions survive a restart; "Sign out everywhere" ends web and connector sessions, also after a restart.
- A public repository's read-level answers carry no organization or project rules and no private references.
- Password mode and local without a password: no grants; connections can't be added or widened on screen (only from the server's file), removing or revoking one works; saved values still apply.
- Fresh check on every write.
- A grant Admin can't lock, unlock, "Use the [parent] value" or restore instructions, launchers, task sources, label or claim length, even when nothing gets looser.
- A key approval made before its maker lost write stops counting at the next merge decision (re-checked with `writer`), for agent keys, repository-owned keys and connector approvals; the maker's own code host approval plus their key's approval count as 1. Approvals through a repository-owned key stop at once when its maker loses write; its tasks and `get_reference` stop 7 days after the maker loses admin; renewing issues a new secret and the old one is refused at once.
- A session signed in only through organization A's provider doesn't apply the account's grants at organization B; with a code host sign-in in the same session it does.
- Linking, unlinking, moving an identity, deleting the account and "Sign out everywhere" are refused with only an organization provider's sign-in, and allowed after a recent code host or server-level sign-in.
- "Stop Ana's grants" survives a restart and applies on a second server copy; her group grants come back only after a newer sign-in through the provider.
- A grant Admin replacing an organization's three-question merge rules with hand-written Advanced rules is refused ("can't tell whether stricter"); the same three questions made stricter are allowed.
- Invite links: a used, expired or withdrawn link is refused; a link's role can't be changed by the person accepting it; an Owner link can't be made; only the hash is stored.
- A reader of a public repository sees no organization or project rules for agents text and no references on any page; a merge decision from an organization rule shows its outcome and level, not its lines.

## Changes to other designs

When this design is approved:
- **Issue #388** (built in step 0): its "organization-owned token that doesn't depend on a maker" becomes the repository-owned key above. The planner amends its "Done when" to: approvals through any key stop at once when the maker loses write, including approvals already stored: the merge decision re-checks each key approval's maker (and each connector approval's account) for live write with the same `writer` lookup as code host reviews and drops those that fail; key approvals stay in the maker's group; a repository-owned key's tasks, `next_task` and `get_reference` stop 7 days after its maker loses admin unless another admin replaces it; renewing or replacing issues a new secret (shown once) and the old one is refused at once; keys end after 90 days unless renewed; **tokens made before the maker's account ID was stored** (`By` set, ID 0) are not exempt: their maker is checked by the stored login, resolving the account ID from the code host's permission answer as `hasWrite` does, and they are refused for everything (tasks, `next_task`, `get_reference`, approvals) when that maker has no write or can't be resolved. Tests for each, including an old token whose maker was removed.
- **UI** "Access" (ui/README.md: pausing needs write): pausing is also open to a grant Member.
- **Projects** "Who sees what" and "Everyone else sees every level's settings read-only": rules for agents and references on any page follow "Pages of public repositories follow the same rule" (section 3); PR #351 already writes this for its Rules for agents screens (:266, :470), and the merge-decision explanation without rule lines applies to merge rules from organization and project levels.
- **Projects** "Who may change what" and "Who sees what": the checks go through `Access.Can` (code host roles as today, plus grants for what the table above allows). `IsOwnerAdmin` and `myRepos` stay as its code host part.
- **Usage** "Who sees usage": "write access" and "admins" mean the Mergepace roles Member and Admin, from either source.
- **Projects** "Who may read what" (PR #351): opening a connection to lower levels is for Owners; it uses the re-check list in section 3; reads go to this design's separate read log.
- **Projects** "Who may change what": pausing agents is open to a grant Member (today: write on the repository).
- **Projects** "Who sees what": a grant Viewer sees the level's pages, including task titles, for repositories they can't open on the code host (settled below).

## Questions

- Settled (needed before step 4): a grant shows Mergepace's pages for repositories the person can't open on the code host, for Viewer and above at that level, task titles included. The Owner chose to share them, the People tab says so when granting ("They'll see settings, stats and task titles of 9 repositories"), and code contents and references never show.
- Who may set up a server-level sign-in method on the hosted server? Proposed: whoever runs the server only, in its file.
- "Sign in with your company" by email domain? Proposed: later, with a DNS check that the organization owns the domain. v1 asks for the organization's name.

## Build order

0. Bugs first (filed 2026-11-01): #384, #385, #386, #387, then #388 (with its "Done when" amended as in "Changes to other designs"), #389, #390.
1. **Accounts and sessions**: tables, GitHub sign-in makes and finds accounts, sessions and their sign-ins in the database with the sealed code host token, the account page with "Sign out everywhere", connector sessions tied to accounts and bound to the code host identity (30 days), `Verify` reading the session row. Two reviewers (authentication). Paths: `internal/auth/**`, `internal/oauth/**`, `internal/store/**`, `internal/web/account.go` (new), `internal/web/templates/**`.
2. **One access check**: `internal/access` (new) with `Can`, code host roles only, failing closed. `permission`, `canEdit` and `need` call it; fresh on writes. No behaviour change beyond #387. Two reviewers.
3. **Connections**: scope, audience and "may serve" in #346's store, enforced in the shared client; who may change a connection in use; "Revoke the secret"; the read and write log. After #346, #347, #348 and PR #351 ("Who may read what"). Two reviewers.
4. **Grants and the People tab**, to accounts first (removing an account grant included), with stricter judged on every repository below and "stricter only when sure" for grants, invite links. After the projects design's levels, locks and audit table (#201–#205). Two reviewers.
5. **Identity providers** (after #346, #347): the OIDC adapter (`Area: identity`), "Your company" sign-in, linking, group grants, "require this sign-in", Entra tenant and group handling, "Stop someone's grants" with `grant_stops`, organization providers vouching only for their organization, account changes needing a code host or server-level sign-in. Two reviewers.
6. **Per-organization sealing keys** with a re-seal migration. Two reviewers.
7. Later: SAML, SCIM, per-person sign-in to outside tools, domain routing.

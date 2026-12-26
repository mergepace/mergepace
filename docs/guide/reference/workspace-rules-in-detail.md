# Workspace rules in detail

Every detail. For the short version, read [How to set rules for a workspace](../how-to/set-rules-for-a-workspace.md).

A workspace's page holds rules and limits for every repository in it at once: who may merge once tests pass, whether agents take tasks, what happens when a merge breaks main, trusted reviewer accounts and which files are risky, and how much agents may do (agents at once, agent starts a day, reviewers at once, the usage budget and more limits). A repository that sets nothing itself follows them. You can also say what repositories may do with each one: change it freely, only make it stricter, or not change it at all.

A project holds no rules: it groups repositories, and each one follows the workspace.

## Open the page

Open `/w/` and the workspace's address on your Mergepace server, for example `https://mergepace.example.com/w/fabrikam` (the old `/o/` addresses redirect to `/w/`). A workspace made from a GitHub organization or account starts with its login as its address, so `/w/acme` keeps working; the code account's login also still opens its workspace's page after a rename.

You see the page when you can open at least one repository of an account connected to that workspace in Mergepace. A workspace with no connected account yet opens on its settings page, **Workspace settings:** and its name, only for the person who made it when sign-in with GitHub is on, and without sign-in only for whoever may change repository settings. Press **Connect to** next to a GitHub organization or account you own. Without sign-in, that person can also rename the workspace, but can't delete it. Until then its other tabs say **Connect an account first**, and to anyone else its address answers as if no workspace had it. The heading is **Workspace:** and its name. It has five tabs:

- **Home**: what needs you, the repositories and the week.
- **Projects**: group repositories into projects. **Open** next to a project opens its page.
- **People**: who has which role here ([Give people a role](../how-to/people.md)).
- **Rules**: the rules below.
- **Team**: how much agents may do in every repository here. See [Set limits for every repository](#set-limits-for-every-repository).

Its name, address, connected accounts, plan and deleting it are no tab: they are on its settings page, `/w/<workspace>/settings`. Open it from **Settings › Workspace**, which lists each of your workspaces with **Open**.

## Rename the workspace

On its settings page, the workspace's owners change **Name and address**: the **Name** and, if you like, the **Address** (lower-case letters, digits and `-`; left empty, it is made from the name), then press **Save**. The page opens at its new address. The old address keeps leading there for 90 days, and no other workspace can take it in that time. A name or address another workspace has is refused, with what you typed kept so you can change it. Anyone else sees the name and address, and that only an owner can change them.

## Connect and disconnect accounts

**Connected** lists each account connected to the workspace, for example "GitHub organization acme · 3 repositories, 2 in projects" (the repositories you can see), with **Move to another workspace** for its admins, and **Disconnect** for the owners of a connected account on its code host and whoever made the workspace. A role given in Mergepace isn't enough to disconnect one, because that makes rules looser.

- **Disconnect** first says what it does, starting "Looser:": the account's repositories stop taking the rules and limits of the workspace. Press **Disconnect** to do it, or **Keep it connected**. Disconnecting the last account takes you back to the home page.
- **Move to another workspace** first shows what moving changes; see [Move an account to another workspace](../workspaces-and-projects.md#move-an-account-to-another-workspace).
- **Connect another account** lists the accounts of your repositories that aren't connected yet. Connecting needs both roles: you own the account on GitHub, and you're an admin of the workspace. Then the row has **Connect to** the workspace's name. Otherwise it says who can: "Ask an owner of GitHub organization beta to connect it." An account in another workspace says so, and names it only to the account's owners.
- **Install on another GitHub account** installs the app where your other code is, so it shows here.
- **Disconnected in the last 30 days** lists the accounts that were disconnected from the workspace, for example "GitHub organization acme was disconnected on 30 Nov 2026: the app was removed." The same list appears when a person disconnected one. To connect it again, an owner of that account and an admin of the workspace connect it under **Connect another account**. The list is empty, and hidden, when nothing was disconnected.
- Work sources (a Jira site, a Linear workspace) are connected on each repository for now.
- On a server that sells plans, **Plan** leads to **Settings › Plan**, where the workspace's plan and its count are.

## Delete the workspace

At the bottom of its settings page, the workspace's owners find **Delete this workspace**. It lists what goes: its projects and every setting at it and below it, with their history; its people's roles, connections and launchers with their secrets; and what Mergepace keeps about the repositories of its connected accounts, which are disconnected. Nothing changes on the code host. Type the workspace's name exactly as shown and press **Delete workspace**.

You need to own every account connected to it on GitHub, since each one's data is deleted; otherwise nothing is deleted, and the page says so. Disconnect the ones you don't own first, or ask their owners. The workspace goes at once; its repositories' data is deleted in the background, as [Deleting everything](../what-mergepace-keeps.md#deleting-everything) describes.

The card at the top says how many of your repositories follow these rules, unless they change them.

## Read the rules

**Rules for every repository** has the sections of a repository's own **Rules**, in the same order:

- **Always**: nothing merges while tests fail. This server fixes it, so no workspace or repository can turn it off.
- **What Mergepace does**: whether agents take tasks (On or Watch only).
- **When agents' pull requests can merge**: who may merge once tests pass, with the lines it stands for, and which files are risky. Without a list of your own, Mergepace's built-in list is used.
- **Merge safety**: what happens when a merge breaks main, waiting for a fresh base, whether an approval counts after main is merged in, undoing a merge, running main's failed jobs again, and trusted reviewer accounts.
- **Merge train**, **When work gets stuck** and **Suggestions**.

A label shows only where it matters. A value without one is this server's default or one the workspace set, and repositories may change it. The labels:

- **Set by the workspace**: repositories can't change it. Values they set before are kept, but don't apply. They apply again if you let repositories change it.
- **Only stricter in repositories**: a repository can make it stricter, never looser. For example, it can ask for more reviewers, or add risky files, but not fewer.
- **Fixed on this server**: whoever runs Mergepace set it and holds it. Only they can change it.
- **Changed in 3 repositories**: how many of the repositories you can see set their own value. Open it for their names; each leads to the setting on that repository. It never counts or names a repository you can't see, and a usage budget has none, because budgets add up.

On a repository's own **Rules** and **Team**, the labels are:

- **Changed here**: the repository set its own value. **Use the workspace value** takes it back, asking "Looser:" first when that is looser.
- **Set by the workspace**: "Only workspace admins can change this." The value shows as text.
- **Fixed on this server**: "Whoever runs Mergepace can change it."
- **May only be made stricter**: the workspace lets the repository go one way.

The line at the top, "This repository changes 2 workspace defaults: …", names each one and leads to it. A value the repository set before the workspace took it over isn't in it, since it doesn't apply.

Rules for agents add up: every agent working in a repository here gets the server's rules, then the workspace's, then the repository's own, with each task and each merge or approval answer. On a public repository, the workspace's rules go only to people with write access there and their agents ([Rules for agents](../../agent-rules.md#where-rules-come-from-and-how-they-add-up)).

Rules for agents and references are the exception to locks: a lock only stops new ones. Rules and references a repository set before the lock keep being sent to agents, marked "Added before acme locked rules". Below the lock, a repository can still remove its own, or keep them, but can't add one or change one: "acme locked rules: you can remove this block, not change it."

Rules a project had when projects became groups still go to the repositories that were in it then, shown as **Rules from project Mobile app** ([Settings, rules and pauses](../workspaces-and-projects.md#settings-rules-and-pauses)).

### The merge train

The merge train (`merge.train`, `auto` or `off`), its size (`merge.train_size`, the most pull requests in one train, 2 to 20) and the trains at once (`merge.trains_at_once`, `auto` or 1 to 4) are set here too, for every repository in the workspace ([merge queue](../../merge-queue.md#when-your-code-host-has-no-queue-mergepaces-merge-train)), under **Merge train** or with the settings API ([API](agent-tools-and-api.md)).

- The nearest one wins: the repository's, then the workspace's, then this server's.
- **Off** is the stricter way. When the workspace holds **off**, or lets repositories only be stricter, no repository can turn the train on. Turning it on lists a "Looser:" line first.
- The size has no stricter way: repositories may change it, or it is set by the workspace. A size outside 2 to 20 is refused.

This server's file can hold them for everyone too: `lock:` in its `.mergepace.yml` takes `merge.train` (`locked`, or `stricter` so repositories can only turn it off) `merge.train_size` (`locked`) and `merge.trains_at_once` (`locked`, or `stricter` so repositories can only lower it) ([settings file](settings-file.md#lock)).

### Trusted CI statuses

Trusted CI statuses (`ci.trusted_statuses`: pairs of a status name and the account that posts it, which count as passed even when that account made commits in the pull request) can be set for the whole workspace too ([settings file](settings-file.md)). The workspace's page doesn't show them yet: set them with `PUT /api/v1/workspaces/{slug}/settings/ci.trusted_statuses`, with a value such as `[{"name": "ci", "by": "octo-ci"}]` ([API](agent-tools-and-api.md)).

- The nearest one that sets a list wins: the repository, then the workspace, then this server. An empty list trusts no status.
- **Fewer statuses** is the stricter way. When repositories may only be stricter, they can keep fewer of its pairs, never add one; with an empty list they can trust no status. A list set by the workspace stays as it is.
- Adding a status lists a "Looser:" line first, such as: Looser: trusted CI statuses: 1 status is added, so it counts as passed even from an account that made commits in the pull request (from workspace acme): `ci by octo-ci`.
- A list Mergepace can't read trusts no status.

## Set rules for agents here

Under the rules, open **Rules for agents**: the rules every agent working in a repository here is told, for any agent tool. It works like the section on a repository's **Rules** page ([Rules for agents](../../agent-rules.md#writing-them-on-the-rules-page)):

- **From above** lists the rules agents get first, read only, each marked with where it comes from, such as "from this server". When no workspace or repository rules are set, it says "Only the starter rules apply here", with **Add rules here**.
- Under **Rules set for workspace acme** the workspace's admins add a rule (a title and its text), edit one, or tick **Remove this rule**, then press **Save**. **Discard** puts the section back as saved. Taking a rule off or changing one lists what gets looser first, and saves only when you press **Use it**.
- Once rules are set here, the section asks **Can repositories in acme add their own rules for agents?** Pick one, then press the button under it. It lists what changes first, as for any other rule, and saves when you press **Lock it** or **Unlock it**. It needs rules set here first: with none, there is no question.
- The workspace holds at most 10 rules, as each repository does, 2,000 characters each and 4,000 in all; a save over a limit is refused with what to shorten.
- When this server locked rules, the section says so ("nothing new can be added here …"), and the rules set here before the lock show as text, with only **Remove this rule**. Changing one is refused: "acme locked rules: you can remove this block, not change it."
- Under **Documents the rules point to** the workspace's admins **Add a document** (a reference) with the same form as on a repository's page: pick where it is, paste its address and give it a title, then press **Save**. Every repository here gets it, after the server's documents and before the repository's own. A document in a repository must be in an account connected to this workspace and one you can read yourself; one in another account is refused ("other belongs to another account. Copy the document into acme."). Each document shows the version pinned and when it was last read, and a newer version waits for **Accept**, as on a repository's page ([references](../../agent-rules.md#references-documents-your-rules-point-to)). Taking one off lists what gets looser first. When this server locked references, no new document can be added here.
- The section ends with "If rules disagree, the higher level wins: server, then workspace, then project, then repository."

Only the owners of a connected account on GitHub change rules for agents and documents; a role given in Mergepace alone doesn't. The workspace's rules show to people who can read a private repository here, or push to a public one; anyone else sees "From workspace acme (not shown)", with no titles. Documents show only to those owners, and to people who can push to a repository here that gets them: pushing to a public repository shows only the documents that are public web pages, since others are never sent to a public repository. Anyone else sees "N references not shown", with no titles, addresses or versions. Never put secrets in rules: every agent reads them.

Under the rules sit two gap lines, for people with write access to a repository here (and the account's owners). They count the repositories you can see, from what Mergepace already saved from each repository's last Setup check, so opening the page asks GitHub for nothing:

- **Rules for agents: none set here. 6 of 9 repositories get only the starter rules.** "None set here" is left out once the workspace sets rules.
- **4 of 9 repositories miss required files.** A file counts only when the repository's settings make it required; each repository in the list names the files it lacks and links to its Setup page.

Open a line to see its repositories. A repository that has no saved check yet, or whose check says "Can't check", is not counted in either number: it is listed under **Not checked yet**. These lines only warn: they never block a task or a merge.

## Change a value

Only the workspace's admins (for your own account, you) can change these. Everyone else sees the same values, without **Change**.

1. Press **Change** next to the value.
2. Pick one of the choices, or for a list type one item on each line and press **Save**.

- If the change is the same or stricter, it saves at once and says what changed, for example "Saved: Agents take tasks: Agents take tasks and merge → Watch only", with **Undo**.
- If anything gets looser, nothing is saved yet. The page lists every line that gets looser, starting "Looser:". **Use it** saves; **Keep** leaves it as it is.
- **Use this server's value** removes the value set here, so the server's applies again.

## With several connected accounts

A workspace can hold code from more than one place: a GitHub organization and a GitLab group, for example. Its rules are one set for all of them: each value is set once, and reaches every repository of every connected account.

Because a change here reaches every one of those repositories:

- Anything that can make rules looser (a looser value, letting repositories set more, **Use this server's value**, rules for agents, trusted reviewer accounts and the like) needs admin on every repository it applies to, on its own code host. Owning an account counts as admin on all of its repositories. Otherwise nothing is saved, and the answer names where you aren't admin: "This change can make rules looser, so it needs admin on every repository it applies to, and you aren't admin of …"
- Stricter changes need a role in the workspace: its maker and the owners of any connected account are its Owners, and they can make a value stricter as an Admin by role can (see below).

With one connected account, its owners change anything.

When an account is disconnected or moved to another workspace, its repositories stop getting this workspace's values, and leave its projects.

## Choose what repositories may change

1. Press **Change** next to the value.
2. Open **Can repositories change this?** and pick **Repositories may change this**, **Only stricter in repositories** (offered where there is a stricter direction) or **Set by the workspace**, and press **Save**.
3. The page lists what the change does first, for example which repositories stop using their own value. Press **Lock it**, **Unlock it** or **Use it** to save it, or **Keep it as it is**.

If something changed while the question was open, nothing is saved: the page shows the question again, as it is now.

## Set limits for every repository

The **Team** tab, **Team for every repository**, has the sections of a repository's own **Team** tab, in the same order: **How many agents at once?**, **When do they work?**, **How much may agents use?** and **More limits**. Limits that can only be set on one repository aren't here.

- **Size**: the fewest and the most agents working at the same time. **Change** offers the sizes **Low**, **Normal** and **High** (2, 8 or 20 at most) and a stepper for **Fewest agents at once** and **Most agents at once**. Lowering Most brings Fewest down with it; Fewest can't go above Most.
- **Agent starts a day**: how many agents Mergepace may start each day. Each repository gets this many; they don't share one pool. It has a stepper.
- **Reviewers at once**: how many reviewers may work on a repository's pull requests at the same time, with a stepper.
- **Usage budget**: an amount of tokens each day or each week, and what happens when it's reached: **Hold new starts** or **Only tell me**. Press **Save the budget**, or **Remove the budget**. Budgets add up: a repository's own budget applies as well as the workspace's. A new budget counts what agents already used this day or week, so it doesn't start from zero; changing a budget's window or what it counts does the same, and changing only its amount doesn't. If Mergepace can't read that usage just now, the budget isn't saved: try again in a minute. A budget with a rolling window or a tier shows here but is changed with the settings API ([Agent tools and API](../reference/agent-tools-and-api.md#settings)).
- **More limits**: **Merges an hour**, **Longest run**, **Review rounds**, **Quiet hours** and **How long a task is held**, each with a stepper. Quiet hours are shown only for now; you can still choose what repositories below may do with them.
- Also under **More limits**: **Biggest task** (an amount of tokens, and **Also hold big tasks**), **Plan limits** (a percent, and **holds all of** this workspace) and **Use what's left before the reset**. Each has a small form, **Use this server's value**, and the same **Can repositories change this?**. Anything that lets agents do more asks **Looser:** first, and every save has **Undo**.

**More limits** is folded into **How fast**, **How long one task may take** and **Tokens and your plan**; each says its numbers while closed. Each limit has the same labels as a rule and changes the same way:

- A lower limit, or a new budget, saves at once and says what changed, for example "Saved: Agents at once: Most 8 · fewest 1 → Most 6 · fewest 1", with **Undo**.
- A higher limit, a bigger size, **Only tell me** and removing a budget ask "Looser:" first and save only on **Use it**. So does an **Undo** that raises a limit.
- **Can repositories change this?** and **Use this server's value** work as for the rules. Every change shows in **Recent changes here**, on both tabs.

Only the workspace's admins get **Change**; everyone else sees each limit as a sentence. Budget amounts count as usage, so they show only to people who may see usage (people with write access, or anyone who can see a private repository): everyone else reads "Usage is shown to people with write access." on the budget, and in **Recent changes here**.

On a server many workspaces share, whoever runs it may also cap how many agent pull requests each workspace merges in a calendar month (UTC), in the server's own file (`org_limits.merges_per_month`, see [the settings file](settings-file.md#org_limits)), or through the workspace's plan. Merges into public repositories don't count. The cap itself can't be changed here, but **Team** shows this month's count against it and when it starts again (nothing shows when no cap is set). When the server has a plan provider, the workspace's admins also get its one button there, **Upgrade** or **Manage plan**; everyone else sees the numbers only. The "has used" and "reached" notes under **Needs you** lead to this row. At the cap, the workspace keeps its full pace for 7 more days; after that, new work starts at the Low pace (2 agents at once) until the month ends, and Stuck says so. Merges, reviews and fixes never stop. A plan with a bigger cap starts a fresh 7 days; a smaller one keeps what was left. To go faster sooner, change the plan in **Settings › Plan** or ask whoever runs the server.

## Try the rules on one repository

**Try it**, under the rules, shows the rules as they apply to one repository.

1. Pick the repository.
2. Press **Try it**.

The page lists each rule for that repository with where its value comes from: this server, the workspace, or the repository itself. To check one pull request against them, follow the link to **Try it** on that repository's **Rules** page.

## See and undo a change

**Recent changes here** lists the last changes saved for the workspace: who, what, the value before and after, and when. The newest change of each value has **Restore**, which puts back the value from before it, asking "Looser:" first when that is looser. See [See a change](../how-to/see-and-undo-a-change.md) for how Restore works.

## Find who changed what

To see everything that changed in the workspace in the last 400 days, open **Everything changed here** under **Recent changes here** on its **Rules** tab. It lists each change and action, newest first, with who made it ("Mergepace" when Mergepace made it itself) and when: values and locks, projects made, renamed, deleted or brought back, and repositories added, removed or moved. **Show older** loads the next 50. To undo a change, use **Restore** in **Recent changes here**; a deleted project comes back with **Undo the delete** on the **Projects** tab.

The workspace's admins see each entry in full, with its "Looser:" lines. Everyone else sees each entry's first words only, because the rest can name repositories, rules for agents or budget amounts they can't see; the list then says "Some entries are shortened here". An entry about a repository you can't open says, for example, "A repository you can't see was moved.", with no name.

To keep the whole list in a spreadsheet, press **Download (CSV)** at the top of **Everything changed here**. You get a gzipped CSV file of every entry of the last 400 days, newest first, with who and when, each worded as the list shows it to you. For one period only, add `from` and `to` to the link's address: see [Download everything](../../usage.md#download-everything).

## If someone else changed it first

If someone saved the same value while you had the page open, nothing is saved and the page says "Someone else changed this at 14:02. Reload to see their change, then make yours again." Reload the page, then make your change again.

## With a role given in Mergepace

Someone given a role on the workspace's **People** tab (see [Give people a role](../how-to/people.md)) counts it here too, in the workspace and every repository of it:

- **Viewer** and **Member**: they see the pages and read the settings, even when they can't open any of the repositories on GitHub, and change nothing.
- **Admin**: they can make a setting stricter, for settings that have a stricter direction (merge rules, limits, budgets and the like): a stricter value, letting repositories change less, this server's value, or a **Restore**. Mergepace saves it only when it can tell, exactly, that no repository gets looser. Otherwise nothing is saved, and the answer says why:
  - "This change makes … looser, so only an owner of acme on GitHub can make it.", with the "Looser:" lines;
  - "Locking this makes 1 repository looser: acme/app. Only an owner of acme on GitHub can make this change." The preview says the same before you save;
  - "Mergepace can't tell whether these rules are stricter. Only an owner of acme on GitHub can save them.", for hand-written merge rules, usage budgets and values Mergepace can't compare.
- Everything else still needs an owner of a connected account on GitHub (for a repository, its admins): anything looser, letting repositories set more, and every change to settings with no stricter direction (the task label, how long a task is held, what agents are told), to trusted reviewer accounts and to which pull requests come from agents. The answer is "Only an owner of acme on GitHub can make this change."

On the **Rules** and **Team** tabs, an Admin by role gets **Change** on the settings they can make stricter, and the page says "You can make these rules stricter. Making them looser needs an owner of acme on GitHub." A change that isn't stricter isn't saved, and the page says why, as above. **Can repositories change this?** offers only the answers that let them change the same or less, and there's no **Undo** after a save, since undoing it would be looser. Owners of a connected account on GitHub change anything, as before.

## When you can't change anything

The page says why, with what to do next:

- **Only the admins of acme on GitHub can change them.** Ask an owner of the account.
- **Mergepace can't tell who administers GitHub organization acme yet.** An owner of it gives the Mergepace app "Members: read" on GitHub; the page links to where.
- **Workspace settings can't be changed without sign-in with GitHub.** Whoever runs this server turns sign-in on ([GitHub App](../../github-app.md)). Values already set keep applying.
- **Workspace and project settings need a database.** Whoever runs this server sets `DATABASE_URL`.

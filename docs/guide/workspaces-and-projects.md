# Workspaces and groups

A **workspace** is the top level of Mergepace: it holds your
**groups**, the **people** who may change them, and the **code and work**
they use. You make it in Mergepace, so it doesn't depend on any one git host.
One workspace can hold code from several places (a GitHub organization, a
GitLab group, your own GitHub account) and work from a tracker (a Jira site,
a Linear workspace). Its groups use all of it, and its rules apply to every
repository in them.

A person with one repository doesn't need to think about this: the first
group is made inside a workspace on the way, and you can see it from
the header.

## Words on screen

- **Workspace**: a team's place in Mergepace, with its name, such as
  "workspace FABRIKAM".
- **Code account**: a GitHub organization or account, or a GitLab group or
  user. Its name always comes with the host, such as "GitHub organization
  mergepace" or "your GitHub account octo-owner".
- **Work source**: a tracker connection, such as "Jira site acme.atlassian.net".
- **Connected**: the accounts whose repositories are in a workspace.
  **Connect to** and **Disconnect** add or take one away, under **Connected
  accounts** on the workspace's **Workspace** page.

## Find your way around

With several workspaces, the home page is **Your workspaces**: each one with
its repositories under it, the one that needs you most first. **Invite
people** and **Open** are next to its name, and the week's numbers are folded
under its repositories. With one workspace, the home page is **All
repositories**.

A workspace opens on its **Home**: first what needs you, three lines and the
rest behind **more**, then its repositories as cards under their groups,
then the week. A card says how the repository is going and how much it merged
this week, the same number its own Today shows; press it to open the
repository. You see only the repositories you can open on their code host.
**Invite people** is at the top, and **Group repositories** (with **Make a
group**) below the repositories, for those who may.

At its top are these tabs: **Home**, **Defaults** (what every repository
starts with), **Knowledge** (what agents know in every repository), **People**
and **Workspace**. A workspace with fewer than two repositories shows no
**Defaults** or **Knowledge** tab.

The repository's name in the header (**Switch**, on pages about no repository)
lists the same workspaces and repositories from every page, the workspace you
are in first.

**Find**, beside it, finds a setting, a task, a person, a repository or a
workspace by the words you use for it. Press it, or **Ctrl K** (**⌘ K** on a
Mac), from any page. The arrow keys go through the answers, Enter opens one and
Escape takes you back to where you were. On a phone it is the magnifying glass.

## Make a workspace

Press **New workspace** in the header's switcher, or on the home page.
Type its name and press **Make workspace**. No account is picked in advance:
pick one to connect it right away, or leave **I'll add it later**. Before an
account is connected you see what that changes in its repositories, and
nothing is made until you press **Make and connect**.

You can pick a code account you own that no team uses in Mergepace yet.
Mergepace gives every new code account a workspace of its own; while nobody
has set that one up, it takes the new name. If your account isn't on the list,
press **Install Mergepace on the account**: GitHub brings you back to
**New workspace**, with the account to pick.

With no account of yours free, the page starts with that step: "First,
install Mergepace on the GitHub account that holds your code." and
**Install on GitHub**. To make a workspace without code anyway, press **Make
an empty workspace instead**.

**I'll add it later**, picked at first, makes the workspace without code: its page opens on its
settings, where you connect code later.

If you install Mergepace on an organization you don't own, GitHub asks one
of its owners to accept it. Mergepace remembers that you asked: until they
accept, Home says "Waiting for an owner of {account} to accept Mergepace." on
any device you sign in on (only you see it). Once they accept, your next
visit goes on with setup. Press **Stop waiting** to install somewhere else
instead; after 30 days the wait ends by itself.

## Settings › Workspace

A workspace's name, address, connected accounts, plan and deleting it are on
its **Workspace** page (`/w/<workspace>/settings`), the last tab of the
workspace. Each row shows the value now and opens a panel:

- **Name and address**: its owners change them and press **Save**. The old
  address keeps leading there for 90 days. Anyone else sees them as text.
- **Connected accounts**: each account whose repositories are in the workspace,
  with how many of them you can see, and **Move to another workspace** and
  **Disconnect** for those who may. **Connect another account** lists the
  accounts of your repositories that aren't in it yet.
- **Plan**, on a server that sells plans: it leads to **Settings › Plan**.
- **Download everything**: the recent changes with **Restore**, then **Everything changed here**, every change kept for the workspace, and **Download (CSV)**, a compressed file (`.csv.gz`) named after the workspace, with who changed what and when.
- **Delete this workspace**, for its owners.

On a server that counts where Mergepace gets in the way of every workspace, there is also **Help improve Mergepace**. It lists what is counted (numbers for each repository and day) and what never is (who did it, code, titles, what anyone typed). An admin of the workspace can turn it off, which deletes what was counted at once. Your server doesn't show it? Then it doesn't count your workspace, unless whoever runs it listed that workspace as their own.

## Connect code and work

Under **Connect another account**, press **Connect to** next to a code
account you own. You need to be the owner of that account on its host and an
Admin of the workspace. If you are an Admin but not the owner, the page says
"Ask an owner of GitHub organization acme to connect it".

Each code account can belong to only one workspace. If it is already in
another, the list says so and you can't pick it here: move it from that
workspace's settings.

A task tracker is connected on a repository's **Work** page, under **Where tasks
come from**.

**Connect to** first shows what connecting changes and changes nothing: how
many repositories come in, what gets looser or stricter on them, and who sees
them from then on. Press **Connect** to do it.

Once a code account is connected, all its repositories follow the workspace's
rules, and they can join its groups. A repository needs no group: those in
none show as **Other repositories**. Roles belong to the workspace, not to an
account: connecting, moving or disconnecting one never gives or takes a role.

## Move an account to another workspace

1. On the workspace's **Workspace** page, open **Connected accounts** and press
   **Move to another workspace** next to the account. With several workspaces to choose from,
   pick one.
2. Read what it changes: what gets looser or stricter on each repository,
   who gains and who loses access. Nothing has changed yet.
3. Press **Move it**, or **Keep it here**.

You need to be an admin of both workspaces. When anything gets looser, it also
takes an owner of the account on its code host. A repository you can't see
counts as looser, because Mergepace can't show you its lines.

Each repository keeps its own changes, its agents and this month's counts. It
leaves the old workspace's groups. Roles, invites and stops given in the
old workspace stay there: nobody gets a role in the new one by the move. If
something changed since the question was shown, nothing moves and you get
the new one.

## Set up several repositories at once

With two repositories or more, the workspace's **Home** has **Set up several**.
Pick what to turn on, [saved work](../saved-work.md) or [token counts](../usage.md),
tick the repositories and press **Turn it on**. Mergepace opens one pull request
in each, and each line of the panel shows its pull request, or why there is none.
It starts in a repository once somebody merges it there. One press takes 20
repositories at most.

You see the repositories where you may change the setup. One that has it already
says so. For saved work, a public repository isn't ticked for you, because anyone
could read unfinished edits there.

## Groups

The workspace's **Home** shows its repositories under their groups. **Group repositories** opens a panel with them, where **Make a group**
makes one inside the workspace. A group belongs to exactly one
workspace, and it can hold repositories from any code account connected to
it, on any host.

### A group's page

A group's page is the workspace's **Home** for just its repositories: how
many there are and how many need you, what needs you, each repository as a
card, and this week's numbers. It shows only the group's repositories you
can see. A group has no settings and no tabs: its rules come from the
workspace and from each repository. The old addresses of a group's
**Rules**, **How much agents may do** and **People** lead to its page.

Members, Admins and Owners of the workspace get:

- **Add repositories**: tick the workspace's repositories to add, each with
  the group it is in now, then press **Add**. Mergepace shows what moves
  before anything does.
- **Rename or delete**: a new name, or **Delete group**, which only removes
  the group; its repositories and their rules stay as they are. A deleted
  group can be brought back for 30 days from **Group repositories**.

**Everything changed here** at the bottom keeps the group's history.

A group holds no settings, budgets, agents or roles: those are on the workspace and
on each repository. If you had a group before that, see [What changed for groups made
earlier](#what-changed-for-groups-made-earlier).

## Who can do what

Each person has one role in the workspace:

- **Owner**: made the workspace, or owns a connected code account on its host.
  Owners can delete the workspace.
- **Admin**: can change rules and limits, connect and disconnect code, and manage
  people. A change that makes rules looser also needs admin on each repository
  it reaches, on the host.
- **Member**: has write access to at least one of the workspace's
  repositories on its host.
- **Viewer**: can read the workspace's pages.

Owners and Admins add more people: press **Invite people** on the workspace's Home (or **Invite someone** on
**People**), pick a role, then type email addresses and press **Send**, or make
an invite link and send it yourself. Each link works once, for 7 days. You can
email 20 people at a time and 50 a day for each workspace. On a server without
email set up, only the link is offered. If the mail server is slow, the page says
who is still being emailed; an invite whose email can't be sent is withdrawn. Or give a role to a login on **People**. Identity provider groups
can be given a role there too.

Roles are given on the workspace only, never on a group: everyone with a
role on the workspace sees all its groups. A group's old **People**
address leads to the group's page.

## Rules and limits

What is set on the workspace's **Defaults** page applies to every repository in
it, unless a repository changes it. Each value can be a default repositories may change,
one they may only make stricter, or one the workspace holds. See [How to set
rules for a workspace](how-to/set-rules-for-a-workspace.md) and
[Workspace rules in detail](reference/workspace-rules-in-detail.md).

## Decisions

**Decisions**, under **House rules for everyone** on the **Knowledge** page
(`/w/<workspace>/decisions`), lists the
decisions people recorded for the workspace's repositories, newest first,
with the repository and the issue each one answers. It only lists: press a
decision to open it on its repository. See [Decisions](../decisions.md).

## Disconnect code, or delete the workspace

- **Disconnect** under **Connected accounts** on the **Workspace** page takes a
  code account's repositories out of the workspace's groups. The page
  first lists what gets looser. It takes an owner of a connected account on
  its code host, or whoever made the workspace: a role given in Mergepace
  isn't enough, as for any change that makes rules looser.
- **Delete this workspace** is the last row of the **Workspace** page.
  Only an Owner can do it: type the workspace's name and press **Delete it**. Its groups, settings and connections go with it, and its
  code accounts are disconnected. Nothing changes on the code host.

If the Mergepace GitHub App is removed from a code account, only that account
is disconnected. The workspace keeps its other code, groups and connections.

## On a shared server with a monthly cap

Some shared servers cap how many agent pull requests each workspace
merges a month. From 80% of the cap, Home shows a line such as
"240 of 300 merged agent pull requests this month · resets 1 Feb" and an
item under Needs you. At the cap, the workspace keeps its full pace for
7 more days, then new work starts at the Low pace (2 agents at once) until
the month ends or the plan changes. Merges, reviews and fixes never stop.
A plan with a bigger cap starts a fresh 7 days, so a workspace that
upgrades after using its 7 days gets them again at the new cap; a smaller
cap (a downgrade, or cancelling back to Free) keeps what was left. If
Mergepace can't read the workspace's plan or its count, All
repositories says so and new work waits until it can.

On a server that sells plans, **Settings › Plan** lists each of your
workspaces with its plan and how much of its cap it used this month,
with a button for the first plan on sale and the rest under **Other plans**
(or **Upgrade** when the server sells one), or **Manage plan** once it pays (changing, cancelling and invoices are
there). From 80% of the cap, **Upgrade** also shows next to
that line. Only the workspace's admins can use them.
Merges into public repositories don't count.

A workspace has one plan, whichever of its code accounts pays for it:
merges from all its accounts count together toward its cap, and its 7
days start when the first of them reaches it. When its accounts have
different plans, the workspace uses the highest (a paid plan before a
free one, then the biggest cap), so nobody loses what they pay for. An
account whose workspace's plan is paid through another account shows
"Paid through …" and no button: the admins of the paying account change
it. If two accounts pay, the workspace keeps using the plan it had, and
both rows say "You pay twice" with the one to cancel under **Manage
plan**. When the plan in use ends while another account still pays, the
other one takes over, so the workspace doesn't drop to Free.

## What changed for groups made earlier

Groups were once called projects and held settings of their own. This is where each
of those went. If you made your first group after that, you can skip this part.

### Shared budgets

A group no longer holds a usage budget. A budget a group had became a
**shared budget** of its workspace, for exactly the repositories that were in
the group then: what they had used this period, and the work already
running, still count in it. Work in one of those repositories needs room in
its own budget, in the shared budget and in the workspace's budget.

The workspace's **Defaults** page lists each shared budget under **How much**
(**Shared budgets**), with the repositories that share it. A repository added to the
group later doesn't join the shared budget, and a repository whose code
account leaves the workspace leaves it. Saving a budget on a group is
refused: set it on the workspace or on the repository.

### Shared connections

A group no longer holds agent connections. Each connection a group had now
serves exactly the repositories that were in the group then: it is still one
connection, with the same secret, so nothing has to be set up again. A paused
one stays paused, and a repository that paused it for itself with **Pause
here** keeps that pause. If the group allowed only its own connections, its
repositories still do: their own connections don't start agents while the
shared ones serve them.

On a repository's **Agents** page, a shared connection shows **From workspace
acme**: the workspace's admins look after it, as for one set on the workspace.
A repository added to the group later doesn't get it. A tracker connected to
a group moved the same way.

### Settings, rules and pauses

A group no longer holds settings. Each setting a group had, its rules for
agents and their references, and its pause, are now **set by the workspace**
on each repository that was in the group then, with the group's lock:

- a locked value can't be changed on the repository;
- an only-stricter value can only be made stricter there;
- an open value is the repository's default, which it can change.

A repository's own values stay as they were, so every repository works
exactly as before. The group's rules for agents are still shown and sent as
**Rules from project Mobile app**, with the same names, so a principle you let
merge still matches. Their references stay as they were, read once for all of
the group's repositories. They don't count in the repository's own list: its
own limit of 10 references and 10 rules doesn't change. A paused group's
repositories stay paused, from the same time.

Each copied value is in the repository's history ("Copied from project Mobile
app when projects became groups"), and open pull requests are checked again.
A repository added to the group later gets none of this, and one moved out
keeps it. Saving a setting on a group is refused: set it on the workspace
or on the repository.

### Roles that were given on a group

A role given on a group became a role on its workspace, at most
**Member**: a group Admin, Owner or Member is now a Member, and a Viewer stays
a Viewer. Someone who already had the same or a higher role on the workspace
keeps theirs. Open invite links of a group and roles given to an identity
provider group moved the same way, and an emailed invite still shows who it
is for. Nobody can see less than before; people who had a role on one group
only now see every group of the workspace. Each Owner sees this once on
**People** ("3 people now see every group here; 1 group Admin or Owner now
has a lower role."), and each moved role is in the group's history.

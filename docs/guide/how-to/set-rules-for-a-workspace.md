# How to set rules for a workspace

A workspace's **Defaults** page sets rules and limits for all its repositories
at once. A repository that sets nothing itself follows them. Every detail is in
[Workspace rules in detail](../reference/workspace-rules-in-detail.md).

## Open the page

Open `/w/<workspace>` on your Mergepace server, for example `/w/acme`. It has
five tabs: **Home**, **Defaults**, **Knowledge**, **People** and **Workspace**. A
workspace with fewer than two repositories shows no **Defaults** or **Knowledge**
tab; their addresses are `/w/<workspace>/defaults` and `/w/<workspace>/knowledge`.
Its name, connected accounts, plan and deleting it
are on **Workspace**.

**Defaults** has two sections: **Agents** (**Who does what**, **How much**) and
**Merging** (**How careful**, **When something goes wrong**, **For engineers**).
**Knowledge** has the rest, under **For everyone** (**House rules for everyone**,
**Documents**), and **In one repository only**: the 5 repositories that added the most
rules and documents of their own, with **See all repositories** and a search over the ones
you can open. A box at the top, **What should agents know?**, starts a new rule. You can also add
a rule, document, skill or decision for everyone from any repository's own
**Knowledge** page: its add panels ask **Who gets it?**, and one of the
repository's own moves to everyone with **Give it to everyone in**.
Each row opens a panel, with the same settings as a repository's own **Agents**,
**Knowledge** and **Merging** pages. Old links to **Defaults** that name a
moved panel, such as `?open=d5`, `?open=d6` or `?connect=`, lead to **Knowledge**.

## Before any code is connected

A workspace made with **I'll add it later** has no connected account yet. Its page
opens on its settings, for you who made it and nobody else. Press **Connect to**
next to a GitHub organization or account you own.

To rename a workspace, connect, move or disconnect an account, or delete the
workspace, see
[Workspaces and groups](../workspaces-and-projects.md#settings--workspace).

## Read the rules

Each row says what repositories start with, and how many of those you can see
have set their own value ("2 of 5 changed something here", or "Same everywhere"). Open the row:
its panel lists them, and each one leads to that setting on the repository.

Nothing merges while tests fail, whatever the rules.

## Change a value

1. Open the row.
2. Pick a choice and save.

Stricter saves at once, with **Undo**. Looser lists the "Looser:" lines first and
saves only when you confirm.

## Choose what repositories may change

In the panel, answer **Can repositories change it?**:

- **Repositories may change this**: the workspace's value is a default.
- **Only stricter in repositories**: they may make it stricter, never looser.
- **Set by the workspace**: they can't change it.

On the repository, a value the workspace holds shows as **Set by the workspace**,
with who can change it.

## See what a repository changes

On a repository's pages, a value it changed is marked **Changed here**. Open it
and press **Use the workspace value** to go back to the workspace's.

## Set rules for agents here

On **Knowledge**, under **House rules for everyone**, admins add rules every agent here is told.
Never put secrets in them: every agent reads them.

While the workspace has no rules of its own, admins can press **Copy these rules
here** under the starter rules. It copies them into the workspace's own rules,
where you can edit or remove each one. Nothing gets looser: the starter rules
stay in force from the server either way.

## Add a document for everyone

On **Knowledge**, under **Documents**, admins add documents every agent here
can read. For Confluence, Notion and SharePoint there is no link to copy:

1. In **Add from your apps**, choose the app in **Where is it?**. It lists the
   pages the workspace's own connection may read; type in **Find a page** to
   search their titles.
2. Tick the ones agents should read and press **Add what is ticked**.

A picked page is saved as a pasted link to it is. An app that isn't connected
offers **Connect** in a new tab, and the list reads again when you come back.
**Paste an address** is still there for anything else. More:
[Pick pages instead of pasting links](../../doc-sources/pick-pages.md).

## Move a rule set in many repositories

When the same rule or reference is set in 3 or more repositories here
(spaces and letter case don't matter), **House rules for everyone** says so. Admins press
**Move it**, check what is added here and which repositories it leaves,
then press **Move it** again. It is one change: if a repository's rules
changed meanwhile, nothing moves and you get the new preview. Others see
only the repositories they can push to.

If the preview lists a public repository, it says that people and agents
with read access only won't see the rule once it moves up (those with write
still do). A repository Mergepace doesn't know to be private counts as
public.

## Set limits for every repository

**Defaults › How much** starts with **Used, last 7 days**: what the repositories
here used, "from 52 of 60 runs" (the runs that reported usage), and each usage
budget that applies with how much of it is used. With no usage reported it says
so and links to Setup, where usage reports are set up. People who may not see a
repository's usage don't see this part.

The same panel holds how many agents at once, when they work, how much they may
use, and the limits for one task. Lower saves at once; higher asks "Looser:"
first.

## Try the rules on one repository

In **Defaults › How careful**, pick a repository and press **Try it** to see
where each value comes from.

## See and undo a change

On the **Workspace** page, open **Download everything**. **Recent changes**
lists the latest changes, with **Restore**. See
[How to see and undo a change](see-and-undo-a-change.md). **Everything changed
here** lists every change of the last 400 days, with **Download (CSV)**.

If someone else changed a value first, nothing is saved: the page shows it as it
is now, so you can choose again.

## With several connected accounts

The rules are one set for all of them. A change that can make rules looser
needs admin on every repository it reaches.

## With a role given in Mergepace

An **Admin** given on **People** can make settings stricter, never looser.
**Viewer** and **Member** can only read. See [Give people a role](people.md).

## When you can't change anything

The page says why and what to do: ask an owner on GitHub, give the app
"Members: read", or ask whoever runs the server to turn on sign-in or a
database.

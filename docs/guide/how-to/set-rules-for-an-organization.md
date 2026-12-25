# How to set rules for an organization

An organization's page sets rules and limits for all its repositories at
once. A repository that sets nothing itself follows them. Every detail is
in [Organization rules in detail](../reference/organization-rules-in-detail.md).

## Open the page

Open `/w/<organization>` on your Mergepace server, for example
`/w/acme`. It has four tabs: **Projects**, **People**, **Rules** and **How
much**. Its name, connected accounts, plan and deleting it are in
**Settings › Workspace**: press **Open** next to it.

## Before any code is linked

To make one, open `/organizations/new`, type a name and press **Make
organization**. That is the only question: the address (`/w/<name>`) comes
from the name. If the name is taken, Mergepace says so and keeps what you
typed. A hosted server limits how many new organizations it takes a day; when
it is full, the page says so and to try again tomorrow.

A new workspace has no connected account yet. Its page opens on its
settings, for you who made it and nobody else. Press **Connect to** next to
a GitHub organization or account you own. Until then, the other tabs say
**Connect an account first**.

## See the organization's projects

**Projects** lists every project of the organization, from every code
account linked to it, with the repositories you can see in each. Projects
with problems come first: tests failing on main, then the most things
waiting for a person, as home shows them; the rest by name. Repositories
that aren't in a project are listed under **Not in a project**. It says "No
projects yet" only when the organization has none.

## Rename the organization

In **Settings › Workspace**, owners change **Name and address**, then press
**Save**. The old address keeps working for 90 days.

## Connect and disconnect accounts

In **Settings › Workspace**, under **Connect another account**, connect a
GitHub organization or account with **Connect to**. You need to own it on
GitHub and be an admin of the workspace. Above the buttons, the page says
what connecting does: the account's repositories join the workspace's
projects and follow its rules, and the people who have access to the
workspace can see them. To undo it, press **Disconnect** under
**Connected**. **Disconnect** says what gets looser first.

## Delete the organization

At the bottom of **Settings › Workspace**, owners open **Delete this
workspace**, type its name and press **Delete workspace**. Nothing changes
on GitHub.

## Read the rules

Each rule says where it comes from (**Set here**, **From this server**,
**Locked by this server**) and what repositories below may do with it:
**set anything**, **only stricter**, or **locked**. Nothing merges while
tests fail, whatever the rules.

## Set rules for agents here

Under **Rules for agents**, admins add rules every agent here is told.
Never put secrets in them: every agent reads them.

While the organization has no rules of its own, admins can press **Use the
starter rules**. It copies the starter rules into the organization's own
rules, where you can edit or remove each one. Nothing gets looser: the
starter rules stay in force from the server either way.

## Move a rule set in many repositories

When the same rule or reference is set in 3 or more repositories here
(spaces and letter case don't matter), the page says so: "The same rule is
set in 4 repositories of acme. Move it to the organization?" Admins press
**Move it**, check what is added here and which repositories it leaves,
then press **Move it** again. It is one change: if a repository's rules
changed meanwhile, nothing moves and you get the new preview. Others see
only the repositories they can push to.

If the preview lists a public repository, it says that people and agents
with read access only won't see the rule once it moves up (those with write
still do). A repository Mergepace doesn't know to be private counts as
public.

## Change a value

1. Press **Change** next to the value.
2. Pick a choice.

Stricter saves at once, with **Undo**. Looser lists the "Looser:" lines
first and saves only on **Use it**.

## When more than one code account is linked

The rules are one set for all of them. A change that can make rules looser
needs admin on every repository it reaches.

## Lock a value for the repositories below

Press **Change**, pick **Only stricter** or **Locked** under **Below this
level**, then **Save the lock**.

## Set limits for every repository

**How much** starts with **Used, last 7 days**: what the repositories here
used, "from 52 of 60 runs" (the runs that reported usage), and each usage
budget that applies with how much of it is used. With no usage reported it
says so and links to Setup, where usage reports are set up. People who may
not see a repository's usage don't see this part.

Below it: agents at once (**Low**, **Normal**, **High**), agent
starts a day, reviewers at once, a usage budget and more limits. Lower
saves at once; higher asks "Looser:" first.

The page says **Below this level: Repositories may set anything** once, at
the top. A row repeats it only when it differs: **Only stricter** or
**Locked**. When repositories set their own size, the **Agents at once** row
says how many ("2 repositories override this").

## Try the rules on one repository

Under the rules, pick a repository and press **Try it** to see where each
value comes from.

## See and undo a change

**Recent changes here** lists the latest changes, with **Restore**. See
[How to see and undo a change](see-and-undo-a-change.md).

## Find who changed what

**Everything changed here** lists every change of the last 400 days, with
**Download (CSV)**.

## If someone else changed it first

Nothing is saved. Reload the page and make your change again.

## Set rules for a project

Press **Open** next to a project on **Projects**. Its page works the same
way, for its repositories only.

## With a role given in Mergepace

An **Admin** given on **People** can make settings stricter, never looser.
**Viewer** and **Member** can only read. See [Give people a role](people.md).

## When you can't change anything

The page says why and what to do: ask an owner on GitHub, give the app
"Members: read", or ask whoever runs the server to turn on sign-in or a
database.

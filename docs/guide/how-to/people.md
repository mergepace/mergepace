# How to give people a role

Anyone who can open an organization or a project in Mergepace sees its
**People** tab (next to **Rules** and **How much**). It lists who has which
role there and why. Only an **Admin** or an **Owner** of that level can
change it; everyone else sees the list and who to ask.

The roles, each including the ones before it:

- **Viewer** sees the level's pages, settings, stats and task titles.
- **Member** also pauses agents.
- **Admin** also makes rules stricter (see [Set rules for an
  organization](set-rules-for-an-organization.md#with-a-role-given-in-mergepace))
  and gives and removes Member and Viewer.
- **Owner** also gives and removes every role.

The owners of the organization on GitHub are Owners here. That is listed on
the tab as "Owner of <organization>, from GitHub" with **Change on GitHub ↗**: change it there, not in Mergepace.

When more than one code account is linked to the organization (a GitHub
organization and a GitLab group, say), whoever made the organization in
Mergepace and the owners of each linked code account are its Owners for
making rules stricter. Making rules looser there needs admin on every
repository it applies to ([Set rules for an
organization](set-rules-for-an-organization.md#when-more-than-one-code-account-is-linked)).

Whoever has a role also sees the level's pages (its **Rules**, **How much**
and **People** tabs) when they can't open any of its repositories on
GitHub. Code and references never show.

## See what each person owns

Under each person's row, one line says what they own at this level and in
its repositories, for example "Added 2 launchers, made 3 access keys, 1
connection". Open it for the list: the launchers they added, the access keys
they made (a repository-owned key says so) and the connections they added,
each with a link to where it is managed (**Team › Each agent**,
**Working access keys**, or **Rules**). It lists only what sits at this level
and in its repositories: another level's or another person's isn't there. A
list is cut at 200; it then says "and N more". Secrets and keys never show.
A launcher saved before Mergepace kept who added it isn't counted here; the
person's own account page lists those. Schedules on a platform's side aren't
known to Mergepace, so none are listed.
Everyone who can open the tab sees it. See [How to handle someone
leaving](someone-leaves.md).

## See who has a role on a repository

A repository's **Team** tab has a **People** section: who has which role
there and where it comes from (the owners of the organization on GitHub, a
role given at the organization, a role given at the project the repository is
in). It is read only. To change a role, press the link under the list: it
opens the **People** tab of the organization or project the role comes from.
Until someone is given a role, it says so. The section is left out when you
can't open that level's **People** tab.

## Give a role to a GitHub login

1. Open the organization or project and press **People**.
2. Under **Give a role**, type their GitHub login, pick the role (Member is
   picked for you) and press **Give the role**.

A role given to a login that has never signed in to Mergepace waits for
them: it applies from their first sign-in.

## Send an invite link

Use a link when you don't know the login, or for someone without a GitHub
account of the organization.

1. On the People tab, under **Or send an invite link**, pick the role and
   press **Make an invite link**.
2. Press **Copy** and send the link. Mergepace shows it **only this once**.

The link works once, for the first person who opens it signed in and presses
**Join**, and for 7 days. Before **Join**, the page names the organization or
project, the role and how many repositories they'll see ("Join acme as
Member"); a link that was used, withdrawn or has expired says so, and to ask
for a new one. An Owner makes Admin links; nobody makes an Owner
link (give Owner to a named login). A level has at most 20 open links.

Open links are listed on the tab without the link itself. Press **Withdraw**
to stop one from working.

## Let members sign in with your company

An owner of the organization on GitHub can set up its own sign-in (your
company's, such as Microsoft Entra, Google Workspace or Okta), under
**Members sign in with …** at the bottom of the organization's **People**
tab. Everyone else sees which sign-in is set and who can change it. A role
given in Mergepace, even Owner, isn't enough: it takes an owner on GitHub,
signed in with GitHub.

1. At your company's sign-in, make an app for Mergepace. Give it the
   **Return address** the tab shows (press **Copy**).
2. On the tab, fill in the **Sign-in address** and the app's **Client ID**
   and **Client secret**. **Allowed tenants** is only for a sign-in that
   serves several companies; **Allowed domains** can stay empty. **More
   settings** holds the group claim, which most sign-ins don't need to
   change. See [Company sign-in](../../company-sign-in.md) for each one.
3. Press **Save**. Mergepace reads your sign-in first and says what's
   wrong if it can't; **Test** does that without saving.

On a server that sells plans, the first setup needs a plan that includes
company sign-in: otherwise the tab says so in place of the form, with
**Open Settings › Plan**. A sign-in already set up keeps working, and can
still be changed and removed, whatever the plan.

The client secret is kept sealed and never shown again: leave it empty to
keep it, or paste a new one to replace it.

**Require this sign-in** (off unless you turn it on): members must then sign
in with your company for a role given in Mergepace at the organization to
count; a GitHub sign-in alone no longer carries it. Roles from GitHub are
unchanged. Turning it off lists what gets looser first, and saves only
when you press **Save anyway**.

Changing the **Sign-in address** or the **Allowed tenants** ends every group
grant that came through the old sign-in, and everyone signed in through it
signs in again. Mergepace lists the group grants it ends before it saves.
**Remove the company sign-in** ends them too. Each change is in the
organization's audit log.

## People who sign in with their company

When your organization has its own sign-in (your company's, such as
Microsoft Entra), people can choose **Sign in with your company** on the
Sign in page and type the organization's name. Their Mergepace account is
found by who the company says they are, never by their email. Roles given
to that account count only at this organization and its projects, and
only for what a role given in Mergepace may do: anything that needs
GitHub (taking work, making rules looser) needs **Sign in with GitHub**.
A role given at another organization doesn't count for a company sign-in
at yours. A company sign-in alone has no GitHub repository list and no GitHub role,
so it shows only what a role given in Mergepace at your organization
allows, and only to read: your organization's, its projects' and its
repositories' rules, and who has which role. Someone with no role there
sees nothing of it, and nobody changes anything with a company sign-in
alone: use **Sign in with GitHub** for that. After a company sign-in, the
Sign in page links to your organization's page. On a project whose
repositories you can't see, the page says to ask an admin of the
organization for access, instead of saying the project is empty. In the browser, open your
organization's page (`/w/` and its name, for example `/w/fabrikam`): its tabs
and its projects' pages show what your role there allows, read-only, and
say **Sign in with GitHub to change them**. Another organization's pages
and repository pages still ask you to sign in with GitHub.

## Link your sign-in methods

One Mergepace account can have several ways to sign in: your GitHub
account and your company's sign-in, for example (at most 10). They're
listed under **Sign-in methods** on your **Account** page.

1. Open **Link another** and choose **Link a GitHub account** (or another
   code host your server lists, such as **Link a GitLab account**), or type
   your organization's name and press **Link your company's sign-in**.
2. Sign in with it. Nothing is signed in or made yet: you come back to
   Mergepace, which asks **Link … to your Mergepace account?**
3. Press **Link**. From then on, signing in with either one opens the same
   account.

When you're signed in with GitHub and then sign in with a linked code host,
such as GitLab, this browser keeps both sign-ins.

Mergepace never links sign-ins by their email, and only from your own
account page in the same browser: a sign-in that comes back without the
link you started there signs in as usual, or fails, and never links.

- **A sign-in that already has its own account.** If it is that account's
  only sign-in method and the account has no roles, access keys, approvals
  or connections, Mergepace offers **Move it here**: that other account is
  deleted. Otherwise, sign in with it, unlink it there, then link it here.
  A company sign-in whose account was used with a GitHub account that made
  agent keys, approvals or connections doesn't move either: sign in with
  that GitHub account once, so they stay with it, then link again.
- **Unlink** on a method removes it, when more than one is left, and ends
  the sign-ins made through it. The one you're signed in with in this
  browser can't be unlinked there.
- **Signed in only with your company?** Your account page offers **Link a
  GitHub account**, once, and only while your roles are all in your
  company's organization (an Owner elsewhere removes the others first:
  roles never move with a sign-in method). You can also delete your
  account, unless agent keys, approvals or connections made through a
  GitHub account it once had are tied to it: sign in with that GitHub
  account once, so they stay with it, then delete. Under **Where you're
  signed in**, **Sign out** on another browser and **Disconnect** on an
  agent app work as with GitHub, with no new sign-in asked: they only end
  your own sign-ins. Nothing else changes through your company's sign-in
  alone (**Sign out everywhere** needs GitHub).

Linking, unlinking, moving and deleting your account (like **Sign out
everywhere**) need a sign-in less than 10 minutes old in this browser,
through GitHub (or, for the two things above, your company). With an older
one, the button takes you to sign in first; press it again when you're back.

Every link, unlink and move is kept with your account. The next time you
sign in, Mergepace shows it first, method first, for example "fabrikam's
company sign-in Ana Lima was linked on Dec 4, 2026. Not you? Unlink it and
sign out everywhere."

## Remove a role

Press **Remove** on the person's row. Admins remove Member and Viewer;
Owners remove any role. Removing a role in Mergepace doesn't touch what
GitHub gives them.

Everything done here is in the level's audit log. Agents can't see or change
roles: do it in your browser.

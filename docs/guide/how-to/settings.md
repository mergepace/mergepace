# How to find your settings

**Settings** in the app bar opens one page with what reaches you, how you sign
in, and your plan. Each row shows what is in force and opens a
panel beside the page. Anything that can't be undone still asks first there.

- **You**: **What reaches you** (the email that says something needs you, and
  **Your digest**), **How you sign in** (your sign-ins, and each browser and app
  that is signed in) and **Delete your account**. Opened from a repository, the
  **What reaches you** panel also has **Go away** (**Set dates** opens
  [its panel](go-away.md) on Today), an issue on GitHub (**Turn it on**) and the
  repository's **daily message to a chat tool**.
- **Plan**: only on a server with plans. Each of your workspaces, with its plan
  and its merged agent pull requests this month. Only a workspace's admins can
  change its plan.
- **Help**: **When Mergepace is down** and **Help and what is new** (guides, what
  changed, and **Report a problem**). Where the server keeps reports, each
  report's page lets you write an answer, or press **It's solved** to close it
  (writing again opens it again).

What waits for you is on **Needs you**, in the bar and the account menu, not in
Settings.

What belongs to one repository is on its **Setup** page: **Setup**, **What
changed here** (every setting that changed, who did it, and **Undo**),
**Download its data**, and **Stop using Mergepace here** (see
[Stop using Mergepace](stop-using.md), admins only). Open it from the repository
menu in the bar, or from the **Setup** button beside the repository on your
workspace's Home, which also says how many steps are left.

A workspace's own settings are on the workspace: its **Defaults** (what every
repository starts with), **People** and **Workspace** (name, connected accounts,
plan, delete) pages. See
[Workspaces and projects](../workspaces-and-projects.md#settings--workspace).

## Connect Confluence for the whole workspace

An admin of the workspace connects Confluence once, and picks which
repositories may use it:

1. Open the workspace, then its **Defaults** tab. (A workspace with one
   repository shows no tab: go to `/w/<workspace>/defaults`.)
2. Under **Documents**, press **Connect** on Confluence.
3. Fill in what it asks (the address, the account email, the spaces and the
   token), tick the repositories that may use it (or **Select all**), and
   press **Save**.

The row then shows the spaces, how many repositories may use it, when it
was last used, and that the token is **Saved**, with who saved it and when:
the token is never shown again. **Change** opens the form again; leave the
token empty to keep it. **Disconnect**, inside the form, says first how
many documents in house rules stop being read.

When the source refuses Mergepace's sign-in (its token ran out or was
revoked there), the row says **Refused since** and the time, and the
repository's Today › Needs you shows one item for it (not one for each
document), with **Sign in again**, to people who may change its rules. Press
it, paste a new token and press **Save**: the item goes. Until then agents
keep getting the text read before, marked with the day it was read. A source
that is only down or slow isn't called refused. A connection you disconnect,
or whose token you revoke, sends agents nothing.

A public repository is listed as "Public, so it never gets private pages"
and can't be ticked. Someone who isn't an admin of the workspace sees the
state and no button. See [Confluence](../../doc-sources/confluence.md).

### Connect with Google

Google Docs connects with a button, where whoever runs the server has set up
its sign-in with Google (see
[Google Docs](../../doc-sources/googledocs.md#for-whoever-runs-the-server)):

1. Under **Documents**, press **Connect with Google** on Google Docs.
2. Google asks you to sign in and shows its own file chooser. Pick the
   documents Mergepace may read, then allow it.
3. Back on **Defaults**, tick the repositories that may use them and press
   **Save**.

The row says whose Google account it reads with, and who connected it.
**Choose documents in Google** picks more; coming back with none changes
nothing. Without the sign-in set up there is no button: **Connect** asks for
a service account's key instead.

### Use the same account

When Confluence or Jira is already connected for the workspace on an
Atlassian Cloud site, the other one's **Connect** form offers **Use the same
account as Confluence** (or Jira), picked already. Then there is nothing to
type but the spaces or projects and the repositories: Mergepace takes the
site, the account email and the token over from the one connected, and never
shows them. Each keeps its own sealed copy of the token, so disconnecting
one leaves the other working. To use another account, pick **Use another
account** and fill the fields in. A Confluence you run on your own server
shares no site with Jira, so it isn't offered there.

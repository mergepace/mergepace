# How to find your settings

**Settings** in the app bar opens one page with everything about you and
the repository you were on, in sections. Each row says what it does and
has one button that takes you to where it's done. Anything that can't be
undone still asks first there.

- **Notifications**: **Needs you** (what waits for you across your
  repositories, and the pull requests you follow), the **Daily digest**
  (see it; a repository's admins press **Change** to pick when it's sent)
  and **Going away** (**Set dates** opens the
  [Going away dialog](go-away.md)).
- **Account**: your sign-in methods and where you're signed in, managing
  what Mergepace may see on GitHub, **Sign out everywhere** and **Delete**
  your account. The last two open the account page with that fold open,
  where you confirm.
- **Workspace**: each of your workspaces, the one of the page you were on
  first, with **Open**: its settings page has its **Name and address**
  (owners change them), the accounts **Connected** to it (**Move to
  another workspace** and **Disconnect** say what gets looser first), **Connect another account**, **Documents**
  (the sources of pages for Rules, such as Confluence, connected once for
  the whole workspace: see below), its plan, and **Delete this workspace**
  at the bottom (owners only). **New workspace** ends the list. See
  [Workspaces and projects](../workspaces-and-projects.md#settings--workspace).
- **Plan**: only on a server with plans. Each of your workspaces, with
  its plan and its merged agent pull requests this month. Only a
  workspace's admins can change its plan.
- **Repository**: **Download its data** (opens the Report's download), and
  **Stop using Mergepace here**, whose **Stop** button opens
  [Stop using Mergepace](stop-using.md) (admins only).
- **Server**: only for whoever runs a self-hosted server: the
  workspaces on it.
- **Help**: **Read the docs**, **What's new** and **Report a problem**. Where the server keeps reports, each report's
  page lets you write an answer, or press **It's solved** to close it
  (writing again opens it again).

Settings opened from a repository's page shows that repository's rows.
Opened anywhere else, the Repository section says to open it from a
repository's page.

## Connect Confluence for the whole workspace

An admin of the workspace connects Confluence once, and picks which
repositories may use it:

1. Open **Settings**, then **Open** on the workspace.
2. Under **Documents**, press **Connect** on Confluence.
3. Fill in what it asks (the address, the account email, the spaces and the
   token), tick the repositories that may use it (or **Select all**), and
   press **Save**.

The row then shows the spaces, how many repositories may use it, when it
was last used, and that the token is **Saved**, with who saved it and when:
the token is never shown again. **Change** opens the form again; leave the
token empty to keep it. **Disconnect**, inside the form, says first how
many documents on Rules stop being read.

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
3. Back on Settings, tick the repositories that may use them and press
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

# How to stop using Mergepace

Mergepace removes what it left on the repository for you, in the right
order, so merges never get stuck.

## Stop using Mergepace

Open **Settings** from the repository's page and press **Stop** under
**Repository › Stop using Mergepace here** (repository admins only). The page lists only what exists in this repository, with counts
("Cancels 3 access keys", "Removes 5 launchers"): a check that isn't
required, a status issue that isn't open, or no launchers leave their step
out. Press **Stop using Mergepace** there and confirm. In this order, it:

1. **Pauses everything**, until someone resumes: nothing merges, starts or
   is handed out (see [How to pause everything](pause-everything.md)).
2. **Stops requiring Mergepace's check**, first, so pull requests never
   wait for a check that won't come. If the check is also required by a
   rule Mergepace didn't make, it says so with a link: remove it there,
   then press the button again.
3. **Closes the status issue**. While the pause lasts, Mergepace doesn't
   open or reopen it.
4. **Removes its task label** (`agent-ready` unless you changed it), only
   if Mergepace made it and no open issue or pull request carries it. A
   label someone made or changed (its description isn't Mergepace's) is
   kept, and so is one still in use: the page says which, and lists it
   below.
5. **Removes its launchers** and their saved secrets, and drops a waiting
   request from **Team › Add an agent › Your CI** to add the launcher once its file is merged.
6. **Cancels the access keys** for this repository. Agents still using
   them are refused from their next call.

Its integration connections (task sources, notifiers) are not removed, and
their saved secrets stay with them. To remove one, open the repository's
**Rules › Customize › More › Where tasks come from** and remove it there.

If a step fails, the page says why and tries nothing after it. Fix it and
press the button again: what is done stays done.

Your rules and history stay. To come back, press **Resume** on
Today, then make new access keys and launchers (the page says which of
these this repository had). **Help** on this page (in the account menu, top
right) opens this how-to.

## What it can't remove

The page lists these with a link each. Remove them yourself:

- its **task label**, if Mergepace kept it (see step 4): remove it once
  no open issue or pull request carries it;
- **workflow files** you added for Mergepace, such as a launcher or the
  step that runs `mergepace ci`;
- **secrets** you saved for its agents in your test setup (CI);
- **scheduled tasks or triggers** you made on an agent's own platform;
- on each computer that runs `mergepace work`: stop it and run
  `mergepace logout`.

## Leave for good

Then uninstall the GitHub App: see [How to uninstall the GitHub
App](uninstall.md). Do it after **Stop using Mergepace**: once the App is
uninstalled, Mergepace can't reach the repository to clean up.

Mergepace keeps your settings and history for 30 days after the App is
uninstalled from every repository of your account, in case you install it
again. After that it deletes them. To delete them at once, the owner of a
personal account can press **Delete this organization's data** at the bottom
of this page. An admin of the repository who is also an admin of its
organization can too, once the GitHub App's **Members: read** permission is
accepted (see [Optional permissions](../../github-app.md#optional-permissions)).
The button appears only when Mergepace has recorded this
repository for your account: it has saved settings for the repository, or
your account deleted this data before. If it doesn't appear, the page says
why. If you're an admin of an organization's repository and the app hasn't
been given **Members: read** yet, the page says so where the button would be,
with a link to the app's settings on GitHub: ask an owner of the
organization to accept it there. If Mergepace can't confirm your account owns the data, remove the
Mergepace app from your account instead: Mergepace deletes the data 30 days
later. On a server without the GitHub App (one that signs in with a token),
the page gives the next step once Mergepace has stopped: press **Delete this
organization's data** when the page offers it. If you run the server, the
page shows **Remove** for the organization at the bottom, as on the admin page
(no need to find it in the admin page's list); it says when a removal is
already under way or was done (pressing it again then deletes what Mergepace
saved since). If your server has no database, there's nothing to remove:
restart the server and what Mergepace keeps about the organization goes, and
its agents' claims when they expire. Otherwise ask whoever runs the server to
remove it. If a deletion started without knowing the organization's GitHub
server, its projects and its repositories' settings wait: on a server
connected to GitHub, press **Delete this organization's data** (or
**Remove**) again to delete them too; on one that isn't, they stay until it
is. While it deletes, the page says when a batch didn't go through:
Mergepace tries again on its own. Waiting for GitHub isn't a failed batch.
If it couldn't check this account with GitHub, try again in a minute.
See [What Mergepace keeps](../what-mergepace-keeps.md#deleting-everything)
and [How to uninstall the GitHub App](uninstall.md).

If Mergepace's server is down instead, see [What to do when Mergepace is
down](when-mergepace-is-down.md).

Next: [Concepts](../concepts.md), or back to [Getting started](../getting-started.md).

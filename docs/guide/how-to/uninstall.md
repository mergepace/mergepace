# How to uninstall the GitHub App

Before you uninstall Mergepace's GitHub App, press **Stop using Mergepace**
first (see [How to stop using Mergepace](stop-using.md)): it removes what
Mergepace left on the repository. Once the App is uninstalled, Mergepace
can't reach the repository any more, so it can't clean up after itself.

## If you already uninstalled it

Remove these yourself on GitHub, in this order, for each repository
Mergepace was on:

1. **Its required check**, first, so pull requests don't wait for a check
   that never comes: **Settings**, then **Rules**, then **Rulesets**:
   delete the ruleset named "Mergepace merge rules". If the check is
   required by branch protection instead: **Settings**, then **Branches**,
   edit the rule and untick "Mergepace merge rules".
2. **The status issue**: the open issue titled "Mergepace: waiting for you", if
   you turned it on. Close it.
3. **Its task label** (`agent-ready` unless you changed it), once no open
   issue or pull request carries it: **Issues**, then **Labels**, then
   delete it.
4. **Workflow files** you added for Mergepace, such as
   `.github/workflows/mergepace-launcher.yml` (and `mergepace-launcher-2.yml`
   and so on, one for each agent added in CI) or the step that runs
   `mergepace ci`: delete them in a pull request.
5. **Secrets** you saved for its agents (for example `AGENT_GITHUB_TOKEN`
   and your agent's API key): **Settings**, then **Secrets and
   variables**, then **Actions**.
6. **Scheduled tasks or other triggers** you made on an agent's own
   platform to start agents for Mergepace: delete them there.

On computers that ran `mergepace work`, stop it and run `mergepace logout`.

## What happens to what Mergepace keeps

Once the App is uninstalled from every repository of an account or
organization, Mergepace keeps its rules, settings and history for 30 days,
in case you add it back. Install the App again within those 30 days and
everything is as you left it, except launchers set at the workspace:
their secrets are deleted as soon as the App is uninstalled,
and they come back paused. Set each one's secret again, then resume it. Setup's "Mergepace is installed" row and the
"Mergepace was removed" page say so too.

After 30 days, Mergepace deletes it by itself: nobody needs to open
Mergepace for it to happen.

It deletes everything it keeps about that account or organization: the workspace's own settings when no other account is connected to it, settings of its repositories, groups,
launchers, integration connections and their secrets, access keys, claims, usage, stats and
history. Nothing on GitHub changes. An access key that also works for
another account's repositories stops working too: make a new one there.

To delete it at once instead, press **Delete this account's data** at
the bottom of any repository's **Stop using Mergepace** page, if the button
is there. It shows to the owner of a personal account, and to an admin of
an organization (an admin of the repository whom GitHub also names an
admin of the organization; this needs the App's "Members: read"
permission), and only when Mergepace has recorded this repository for
that account. It asks first, then shows **Deleting…** (or, after an
uninstall, **Waiting to confirm the app is uninstalled from {owner}…**
until GitHub confirms it) until it has the total, then
**Deleting… (n of m)** until it's done. If a batch doesn't go through, the
page says so: Mergepace tries again on its own. It can't be undone. If the button isn't there, the page says why:
remove the Mergepace app from your account, and Mergepace deletes the data
30 days later.

Next: [How to stop using Mergepace](stop-using.md), or back to
[Getting started](../getting-started.md).

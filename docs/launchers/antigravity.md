# Google Antigravity

Antigravity signs in to Mergepace itself, so you paste no key. You add
Mergepace once, and then the agent asks Mergepace for its tasks. To have
Mergepace start it when there is work, run it
[on a computer you leave on](#start-it-when-there-is-work).

## Set it up

1. **Add Mergepace to Antigravity.** In Antigravity, open **Plugins**, then
   **Installed**. Next to **MCP Servers**, press **+**, then **Custom**, and
   paste this address:

   ```
   https://app.mergepace.com/mcp
   ```

   Press **Add**, then **Authenticate**, and sign in with GitHub.

   With its command line, run `agy mcp add mergepace https://app.mergepace.com/mcp`.
   Then start `agy`, type `/mcp`, pick `mergepace` and choose **Authenticate**.

2. **Give it work.** Say: "Get your next task from Mergepace in
   `<owner>/<name>`." (Use your repository's name, like `acme/app`. The Agents
   page shows the sentence with it filled in.) When Antigravity asks, allow
   Mergepace's tools.

## Start it when there is work

Mergepace can start Antigravity on a computer you leave running, in a worker.
On the **Agents** page, press **Add an agent**, pick **Google Antigravity**,
then **A computer or server**, and follow the steps.
[What runs, and what it may do](../agents/antigravity.md).

## If you used Jules

Google closed Jules on December 31, 2026, and names Antigravity as what to use
instead. Antigravity doesn't start when an issue gets a label, so connect it as
above. Then remove the Jules connection under **Agents › Connections**: it
starts nothing any more, and Mergepace gives its tasks to your other agents.
If `agents.labels` in your `.mergepace.yml` lists `jules`, take it out.

## If it doesn't work

See [when an agent you connected can't reach Mergepace](README.md#when-an-agent-you-connected-cant-reach-mergepace).
Mergepace claims each task it hands Antigravity, so no other agent gets the
same issue ([how it counts](README.md#how-mergepace-counts-their-work)).

# Grok Build (formerly Cursor)

Cursor is now Grok Build. To have Mergepace start it on a computer you leave running, see [Grok Build's command line](../agents/grok-build.md). This page is for when you work with it yourself.

Grok Build signs in to Mergepace itself, so you paste no key. You add Mergepace
once in Grok Build's settings, and then the agent asks Mergepace for its tasks.

## Set it up

1. **Add Mergepace to Grok Build.** In Grok Build's settings, add a new MCP server
   and paste this into the file it opens. Sign in with GitHub when Grok Build
   asks.

   ```json
   {
     "mcpServers": {
       "mergepace": { "url": "https://app.mergepace.com/mcp" }
     }
   }
   ```

2. **Give it work.** In the agent chat, say: "Get your next task from Mergepace
   in `<owner>/<name>`." (Use your repository's name, like `acme/app`. The
   Agents page shows the sentence with it filled in.) For its cloud agents, a team admin adds the server in
   its dashboard instead.

## If it doesn't work

See [when an agent you connected can't reach Mergepace](README.md#when-an-agent-you-connected-cant-reach-mergepace).
Mergepace claims each task it hands Grok Build, so no other agent gets the same
issue ([how it counts](README.md#how-mergepace-counts-their-work)).

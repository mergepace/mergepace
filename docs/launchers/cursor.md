# Cursor

Cursor signs in to Mergepace itself, so you paste no key. You add Mergepace
once in Cursor's settings, and then the agent asks Mergepace for its tasks.

## Set it up

1. **Add Mergepace to Cursor.** In Cursor's settings, add a new MCP server
   and paste this into the file it opens. Sign in with GitHub when Cursor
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
   Agents page shows the sentence with it filled in.) For Cursor's cloud agents, a team admin adds the server in
   Cursor's dashboard instead.

## If it doesn't work

See [when an agent you connected can't reach Mergepace](README.md#when-an-agent-you-connected-cant-reach-mergepace).
Mergepace claims each task it hands Cursor, so no other agent gets the same
issue ([how it counts](README.md#how-mergepace-counts-their-work)).

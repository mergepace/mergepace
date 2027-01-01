# Notion

Give your agents a Notion page to read, such as a product plan. Add it under
**Knowledge › Documents and skills**. Mergepace reads only the pages you name; it
never searches your Notion account, not even to list titles.

## What to connect

1. In Notion, make an **internal integration** (notion.so/profile/integrations).
   Give it only **Read content**. It needs no comment, user or write access.
2. Share each page you want agents to read with that integration (the page's
   **...** menu, then **Connections**). Sharing a page shares its child pages.
3. A workspace admin connects Notion once for the workspace: open the
   workspace's **Knowledge** page and, under **Documents**, press **Connect** on
   Notion. Then paste the integration's token, list the pages it may read, one per
   line, each as the page's ID with dashes and lower case, like
   `01234567-89ab-cdef-0123-456789abcdef` (the last 32 characters of the
   page's address, with dashes added), and choose the private repositories it
   may serve. Any other form is refused when you save, and the message shows
   what to write. **Test** reads each page and says which ones it couldn't.
4. Add a page under **Knowledge › Documents and skills**: pick it by its title
   (below), or paste its address.

The token is kept sealed and is never shown again, logged or put in an error.
A connection that lists no pages reads nothing.

## Pick pages

Pages can be picked by their titles instead of pasting links: see
[Pick pages](pick-pages.md). Mergepace lists the titles of the connection's own pages (at most 20, one read each): only those may be read, so Notion's search isn't used.

## Address

A page to read, named in a reference, as its address, like `https://www.notion.so/Handbook-0123456789abcdef0123456789abcdef`,
or just its ID. Addresses on `notion.so` and `notion.site` are accepted.

Put a `+` after the address to read its child pages too, like
`https://www.notion.so/Handbook-0123456789abcdef0123456789abcdef+`. At most 50
child pages are read, each under its own heading; when there are more, the
text says how many were left out.

## What Mergepace reads

- Only the pages in the connection's list, and the child pages of a page
  whose address ends with `+` (at most 50). A page outside the list is refused,
  whatever the address says. A child page is read only when Notion says the
  folder's page is its parent; any other page, or one whose parent Notion
  doesn't say, is refused.
- Only reads: Mergepace never writes to Notion.
- Headings, paragraphs, bold, italic, code, links, bulleted and numbered
  lists, to-dos, quotes, callouts, code blocks and tables become Markdown.
  A code block inside a list keeps the list's indent on every line. Images,
  files, embeds and comments are left out.
- The text is data for the agent to read. It never changes a rule or a
  permission.
- A document is cut at 200 KB (the text ends with "cut at 200 KB"). A very
  large page (many nested blocks) is refused with a note to split it.
- The version is the page's **last edited time**.
- Mergepace reads the page again once a day to find changes.

## Who may read it

Notion's integration token has no idea who is asking, so the list of pages on
the connection is the limit on what a reference can name. Its pages are
private: they are never sent to a public repository. Mergepace checks the
list again every time it sends a page, saved text included: a page taken off
the list is never sent again.

**For engineers:** in the API and the settings file this source is `notion`. See
[Integrations](../integrations.md#doc-sources) for how these sources are built.

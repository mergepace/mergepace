# Notion doc source

> **Can't be connected yet.** This server has no way to connect Notion, so it isn't offered when you add a document, and a document already added from it says it isn't connected. It comes back by itself once it can be connected.

The `notion` source reads a Notion page as Markdown, so an agent can be given
it as a reference. It reads only the pages you name, never a search of your
Notion account.

## What to connect

1. In Notion, make an **internal integration** (notion.so/profile/integrations).
   Give it only **Read content**. It needs no comment, user or write access.
2. Share each page you want agents to read with that integration (the page's
   **...** menu, then **Connections**). Sharing a page shares its child pages.
3. Paste the integration's token into the connection, and list the pages it
   may read, one per line, each as the page's ID with dashes and lower case,
   like `01234567-89ab-cdef-0123-456789abcdef` (the last 32 characters of the
   page's address, with dashes added). Any other form is refused when you
   save, and the message shows what to write.

The token is kept sealed and is never shown again, logged or put in an error.
An organization connects once; each level then picks pages inside that list.

## Address

A page to read, named in a reference, as its address, like `https://www.notion.so/Handbook-0123456789abcdef0123456789abcdef`,
or just its ID. Addresses on `notion.so` and `notion.site` are accepted.

## What Mergepace reads

- Only the pages in the connection's list, and the child pages of a page that
  is named as a folder (at most 50). A page outside the list is refused,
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
private: they are never sent to a public repository.

See [Integrations](../integrations.md#doc-sources) for how doc sources are
built.

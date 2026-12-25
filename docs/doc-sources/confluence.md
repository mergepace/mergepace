# Confluence doc source

> **Can't be connected yet.** This server has no way to connect Confluence, so it isn't offered when you add a document, and a document already added from it says it isn't connected. It comes back by itself once it can be connected.

The `confluence` source reads pages of your Confluence as text, so an agent
can be given them as a reference. It needs a connection: an organization
connects Confluence once, and its repositories use it.

## How to connect it

Open **Integrations**, pick **Confluence** and fill in the three things
below. Press **Test**: Mergepace makes one harmless read and says what it
found, or what to fix. Pages from Confluence are given to agents as
references once references are served (#354); until then the connection is
saved and tested, and nothing is read for agents.

## What to connect

- **Confluence address**: where your Confluence is, like
  `https://acme.atlassian.net/wiki`. It must start with `https://` and be a
  public address.
- **Token**: an API token. On Atlassian Cloud, make one for an account and
  give its email in **Account email**. On a Confluence you run yourself, make
  a personal access token and leave the email empty.
- **Spaces**: the space keys Mergepace may read, one per line, like `ENG`.

## The narrowest permission needed

Use an account that can only **view** the spaces you list, and nothing else:
Mergepace never writes to Confluence. Mergepace reads only the pages a
reference names, in the spaces you list; it never searches your Confluence.
A page in another space is refused, whatever its address says.

## Address of a reference

- A page's address, like
  `https://acme.atlassian.net/wiki/spaces/ENG/pages/12345/Handbook`.
- The space and the page number, like `ENG:12345`.
- Just the page number, when the connection lists one space.
- Add `+` at the end (`ENG:12345+`) to read the page and its child pages too
  (at most 50, each under its own heading).

## What Mergepace reads

- Each page is read through Mergepace's shared client for outside services:
  addresses on a private network are refused, redirects aren't followed, and
  a call that takes too long is given up.
- The page as Confluence shows it becomes Markdown: headings, lists,
  paragraphs and tables. Images and comments are dropped.
- The text is data for the agent to read. It never changes a rule or a
  permission.
- A document is cut at 200 KB (the text ends with "cut at 200 KB").
- The version is the page's version number. With child pages it also lists
  theirs, so a change to any of them is a new version.
- Changes: when a signed webhook for page updates is set up, Confluence tells
  Mergepace and the page is read then. Otherwise Mergepace reads it once a
  day.
- A reference read through this connection is private: it is never sent for a
  public repository, and only for the repositories the connection may serve.

Mergepace keeps the token sealed and never shows it again.

See [Integrations](../integrations.md#doc-sources) for how doc sources are
built.

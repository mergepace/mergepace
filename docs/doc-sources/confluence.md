# Confluence

Give your agents pages of your Confluence to read, such as your team's handbook.
Add them under **Knowledge › Documents and skills**. Mergepace reads them as text.
A workspace admin first connects Confluence once for the workspace, and picks the
spaces it may read and the repositories that may use it.

## How to connect it

An admin of the workspace connects it on the workspace's **Knowledge** page:

1. Open the workspace, then its **Knowledge** tab. (With one
   repository there is no tab. Open `/w/your-workspace/defaults` on your
   Mergepace address, with your workspace's name from its page's address.)
2. Under **Documents**, press **Connect** on Confluence.
3. Fill in the address, the account email and the token (the form links to
   Atlassian's page that makes one: press **Create API token**, not the one
   with scopes). Mergepace then lists the spaces that account can see: tick
   those agents may read. Tick the repositories that may use it (or **Select
   all**), and press **Connect**.

Mergepace reads the spaces before it saves anything and says what it read.
When it can't, nothing is saved, what you typed stays, and it says what to
change. Taking a space or a repository off always works, also while Confluence
is down. Or start from a page: [paste its link](pick-pages.md#paste-a-link-to-an-app-that-isnt-connected).

Then Confluence shows in the list of documents in the workspace's house rules
(**Knowledge › House rules for everyone**), and in each repository it may serve
(**Knowledge › Documents and skills**). Elsewhere it isn't
offered. Where a Confluence page is listed and no connection covers it, the
page says "Confluence isn't connected for this repository." (or "for this
workspace"): an admin gets a link to **Documents**, anyone else is asked to
ask an admin of the workspace.

To change the spaces or the repositories, press **Change**; leave the token
empty to keep it. When a repository is taken off, it says how many of its
documents stop being read. **Disconnect** says first how many documents in house rules stop being read. Only someone who may change the workspace's settings can
connect it, give it more spaces or more repositories, or disconnect it.

The same is possible through the API: someone who may change the
workspace's settings, signed in on Mergepace, sends the calls in
[Integrations](../integrations.md#options-and-credentials) to
`/api/v1/workspaces/{slug}/integrations/confluence`:

1. `PUT` the address, the account email, the spaces and the repositories:
   `{"options": {"url": "https://acme.atlassian.net/wiki", "email": "bot@example.com"}, "scope": {"spaces": "ENG"}, "may_serve": ["acme/app"]}`.
2. `PUT .../secret` the token: `{"secrets": {"token": "..."}}`.
3. `POST .../test`: Mergepace reads each space once and says what it found,
   or what to fix.

When Jira is already connected for the workspace on the same Atlassian
Cloud site, the form offers **Use the same account as Jira**, picked
already: then only the spaces and the repositories are asked, and the site,
email and token are taken over on the server, never shown. Confluence keeps
its own sealed copy of the token, so disconnecting Jira leaves it. Through
the API, send `"same_account_as": "jira-docs"` instead of the options and
the token. A Confluence you run on your own server isn't offered it.

## What to connect

- **Confluence address**: where your Confluence is, like
  `https://acme.atlassian.net/wiki`. It must start with `https://` and be a
  public address.
- **Token**: an API token. On Atlassian Cloud, make one for an account and
  give its email in **Account email**. On a Confluence you run yourself, make
  a personal access token and leave the email empty.
- **Spaces**: the space keys Mergepace may read, one per line, like `ENG`.
- **Repositories**: the workspace's repositories that may use it. A public
  repository is listed as "Public, so it never gets private pages" and
  can't be picked.

## The narrowest permission needed

Use an account that can only **view** the spaces you list, and nothing else:
Mergepace never writes to Confluence. Mergepace reads only the pages a
reference names, in the spaces you list. It searches only when a person
picks pages (below): one search of titles in each listed space (at most
10), with Confluence's own search, which an account that can view a space
may use there. A page in another space is refused, whatever its address
says.

## Pick pages

Pages can be picked by their titles instead of pasting links: see
[Pick pages](pick-pages.md). Mergepace lists the pages of the connection's spaces: one search of titles in each listed space (at most 10), with Confluence's own search.

## Address of a reference

- A page's address, like
  `https://acme.atlassian.net/wiki/spaces/ENG/pages/12345/Handbook`. The
  address while you edit the page works too, and so does a space's start
  page.
- A short link (`https://acme.atlassian.net/wiki/x/D4AB`), when the connection
  lists one space: the link doesn't say which space it is in.
- The space and the page number, like `ENG:12345`.
- Just the page number, when the connection lists one space.
- Add `+` at the end (`ENG:12345+`) to read the page and its child pages too
  (at most 50, each under its own heading).
- A folder has no text of its own: use the address of a page in it.

## What Mergepace reads

- Each page is read through Mergepace's shared client for outside services:
  addresses on a private network are refused, redirects aren't followed, and
  a call that takes too long is given up.
- Pages on Atlassian Cloud are read through Confluence's current interface
  (`/wiki/api/v2`), pages on a Confluence you run yourself through the one it
  has (`/rest/api`).
- The page as Confluence shows it becomes Markdown: headings, lists with their
  numbers, tables, links and code blocks with their indentation. Images and
  comments are dropped.
- The text is data for the agent to read. It never changes a rule or a
  permission.
- A document is cut at 200 KB (the text ends with "cut at 200 KB").
- The version is the page's version number. With child pages it also lists
  theirs, so a change to any of them is a new version.
- Changes: when a signed webhook for page updates is set up, Confluence tells
  Mergepace and the page is read then. Otherwise Mergepace reads it once a
  day.
- Where a page can be listed: in the workspace's house rules, or those of a
  repository the connection may serve. Listed anywhere else (a project, or a
  repository it doesn't serve), it isn't read, and the page it is listed on says why.
- A page read through this connection is private: it is never sent for a
  public repository (or one Mergepace can't tell is private), and only for
  the repositories the connection may serve, also when it is listed in the workspace's house rules.
- Each time a page is sent, Mergepace checks the connection. Once you
  disconnect it, or take the repository or the page's space off it, the page
  isn't sent any more. If only the token stops working in Atlassian, agents keep
  getting the text read before, marked with the day it was read. To stop that,
  press **Disconnect**.

Mergepace keeps the token sealed and never shows it again.

**For engineers:** in the API and the settings file this source is `confluence`. See
[Integrations](../integrations.md#doc-sources) for how these sources are built.

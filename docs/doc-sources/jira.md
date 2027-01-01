# Jira documents

Give your agents a Jira issue or epic to read, such as the plan behind a feature.
Add it under **Knowledge › Documents and skills**. Mergepace reads the issue's
description as text. A workspace admin first connects Jira once for the
workspace, and picks the projects it may read and the repositories that may use
it.

This connection only reads, and is apart from the Jira a repository connects to
[hand out tasks](../tasks.md): neither is ever used for the other.

## How to connect it

An admin of the workspace connects it on the workspace's **Knowledge** page:

1. Open the workspace, then its **Knowledge** tab. (With one
   repository there is no tab. Open `/w/your-workspace/defaults` on your
   Mergepace address, with your workspace's name from its page's address.)
2. Under **Documents**, press **Connect** on Jira.
3. When Confluence is already connected for the workspace on the same
   Atlassian Cloud site, **Use the same account as Confluence** is picked
   already: the site, email and token are taken over on the server and never
   shown. Otherwise fill in the site, the account email and the token.
4. Tick the projects agents may read, tick the repositories that may use it
   (or **Select all**), and press **Connect**.

Jira keeps its own sealed copy of a token taken over, so disconnecting
Confluence leaves Jira working.

The same is possible through the API: someone who may change the
workspace's settings, signed in on Mergepace, sends the calls in
[Integrations](../integrations.md#options-and-credentials)
to `/api/v1/workspaces/{slug}/integrations/jira-docs`:

1. `PUT` the site, the account email, the projects and the repositories:
   `{"options": {"url": "https://acme.atlassian.net", "email": "bot@example.com"}, "scope": {"projects": "MOB"}, "may_serve": ["acme/app"]}`.
   With Confluence connected on the same site, send
   `{"scope": {"projects": "MOB"}, "may_serve": ["acme/app"], "same_account_as": "confluence"}`
   instead, and skip the next step.
2. `PUT .../secret` the API token: `{"secrets": {"token": "..."}}`.
3. `POST .../test`: Mergepace reads each project once (at most 10) and says
   which it read, or what to fix.

Then Jira shows in the list of documents in the workspace's house rules
(**Knowledge › House rules for everyone**), and in each repository it may serve
(**Knowledge › Documents and skills**). Elsewhere it isn't offered.
`DELETE .../jira-docs` removes the connection and its token.

## What to connect

- **Jira site**: the address of your site, like `https://acme.atlassian.net`,
  with nothing after the name.
- **Account email** and **API token**: the form links to Atlassian's page
  that makes one. Press **Create API token**, not the one with scopes. Use an
  account made for Mergepace. The token is sealed when it is saved and never shown again.
- **Projects**: once the token is there, Mergepace lists the projects the
  account can see: tick those agents may read. They are read before anything is
  saved, so a project that doesn't exist is never saved.
- **Repositories**: the workspace's repositories that may use it. A public
  repository can't be picked.

The narrowest permission that works: an account that can only **browse** the
projects you list. Mergepace never writes to Jira from this source, so the
account needs no edit or admin permission.

## Pick pages

Issues can be picked by their titles instead of pasting links: see
[Pick pages](pick-pages.md). Mergepace searches the titles in each listed
project (at most 10), with Jira's own search.

## Address

The issue's address, like `https://acme.atlassian.net/browse/MOB-123`, or its
key, like `MOB-123`. An epic works the same way.

## What Mergepace reads

- Only the issue's title, description and last update time, from the issue
  you named. It never searches Jira, and linked issues and pages aren't
  followed: add them as references of their own.
- The description becomes Markdown: headings, lists, code, quotes and tables
  are kept. Images, attachments and comments are left out.
- The text is data for the agent to read. It never changes a rule or a
  permission.
- A document is cut at 200 KB (the text ends with "cut at 200 KB").
- The version is the issue's last update time: it changes when the issue is
  edited.
- An issue in a project that isn't in the connection's list is refused
  before anything is sent, with a message naming the project. A project
  taken off the list stops its issues at once: what was read before isn't
  sent either.
- These documents are private: they are never given to agents working in a
  public repository, nor to a repository the connection doesn't serve.

## How changes are found

Mergepace reads the issue again once a day.

**For engineers:** in the API and the settings file this source is `jira-docs`. See
[Integrations](../integrations.md#doc-sources) for how these sources are built.

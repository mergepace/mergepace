# Jira doc source

> **Can't be connected yet.** This server has no way to connect Jira, so it isn't offered when you add a document, and a document already added from it says it isn't connected. It comes back by itself once it can be connected.

The `jira` source reads the description of one Jira issue or epic as text, so
an agent can be given it as a reference.

## What to connect

A connection to Jira has three things:

- **Jira site**: the address of your site, like `https://acme.atlassian.net`.
- **Account email** and **API token**: make the token at
  id.atlassian.com, under Security, then API tokens. Use an account made for
  Mergepace. The token is sealed when it is saved and never shown again.
- **Projects**: the Jira projects Mergepace may read, one key per line, like
  `MOB`. An organization connects once and each repository only reaches what
  it was given.

The narrowest permission that works: an account that can only **browse** the
projects you list. Mergepace never writes to Jira from this source, so the
account needs no edit or admin permission.

If Jira is also connected as a task source, it uses the same site, email,
token and projects: connect once.

## Address

The issue's key, like `MOB-123`. An epic's key works the same way.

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
- A call for a project that isn't in the connection's list is refused before
  anything is sent, with a message naming the project.
- These documents are private: they are never given to agents working in a
  public repository.

## How changes are found

When a Jira webhook ("issue updated") is set up for the connection, Mergepace
reads the issue when Jira tells it. Without one, Mergepace reads it again
once a day.

See [Integrations](../integrations.md#doc-sources) for how doc sources are
built.

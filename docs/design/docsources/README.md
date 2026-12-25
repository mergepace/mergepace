# Documents from Jira, Google Docs, Notion and SharePoint (design, 2026-12-25)

Owner request (owner, 2026-12-25): documents from more places than Confluence, connected once for a workspace.

> This design adds to the access design ("Connections") and the projects design ("References", "Who may read what"). Where it says nothing, they hold. It uses what #1015 and #1141 built for Confluence.

## Problem

All four readers are written and tested, but nobody can connect them: only Confluence reads through a workspace's connection. And two of them would be hard to connect as they are: the admin has to find each document's ID and paste it in a list, then add the same document again on Rules.

**It works when** an admin connects a source in one form, and from then on adds a document by pasting its address.

**It fails if** a document reaches a repository it wasn't meant for, or a token that ran out is noticed only when agents work from old text.

## What each one needs

| Source | What the admin gives | What it may read | Address |
| --- | --- | --- | --- |
| Jira | site, email, token | projects | `MOB-123` |
| Notion | an integration's token | pages, and their child pages | the page's address |
| Google Docs | a service account's key | documents shared with that account | the document's address |
| SharePoint and OneDrive | an Entra app's three values | sites | the document's address |

They are drawn by #1141's page from each `Spec`. No new page, table or permission.

- **Jira is one connection for documents, apart from the one for tasks.** The task one belongs to a repository and may write. This one only reads, for a workspace.
- **One Atlassian account, typed once.** When Confluence or Jira is already connected in the workspace, on the same site, the other's form offers **Use the same account**: site, email and token are taken over on the server and never shown. The spaces or projects are still picked.
- **Child pages** are read with a `+` after the address, for Notion as for Confluence.
- **Short links** (`1drv.ms`) are refused, with "Open it and copy the address from your browser": Mergepace can't tell which site one is on without a call.

## Adding a document gives access to it

Today a document outside what the connection may read is refused. New: on Rules, whoever may widen the connection is asked in the same step:

> Google Docs can't read this document yet. **Let it read this document** · Cancel

- One press adds that one entry (a document, page, space, project or site) to the connection, and the document to Rules. Both are recorded, and the first shows as "Looser:", as any widening does.
- Anyone else sees "Ask an admin of the workspace."
- So nobody types an ID. The connection's page shows what it may read by title, each with Remove. A connection that lists nothing reads nothing, and may be saved like that.
- It never widens by itself: not from an agent, a task, or a document that links to another.

## When a source says no

A token that ran out makes each document fail alone today. New: when a source refuses the connection's sign-in, the connection says so ("Refused since 25 December, 09:12"), and its admins get **one** Needs-you item with a link to the form, not one for each document. Agents keep the text Mergepace has, marked with the day it was read. It ends with the next read that works.

A connection an admin removed or revoked is different: then nothing is sent, as today.

## Connecting with a button

Keys work on every server, also one a team runs itself, so they come first. But a Google key needs a Google Cloud project, which most admins don't have. Where whoever runs the server has set up a sign-in with the source, the form starts with **Connect with Google** and keeps "Use a key" under it.

- **Google first.** Its narrowest permission covers only the files a person picks in Google's own window ([Google's guide](https://developers.google.com/workspace/drive/api/guides/api-specific-auth)). Picking a folder doesn't include the files in it.
- The connection stays the workspace's. It stops when the person who connected it loses access there, and says so as above.
- Notion, Atlassian and Microsoft can follow with the same parts.

## Changes

Mergepace reads a document again once a day, as today. A signed event from the source is a later step (Confluence and Jira have the reading part; Notion sends signed events too).

## Never

- A search of a site, a drive or a workspace.
- A private document, or its title, sent to a public repository.
- Text from a document treated as a rule, or as permission.
- Writing to a source.

## Ways considered

| Way | For | Against |
| --- | --- | --- |
| Finish the four readers on Confluence's connection (picked) | One page, one set of checks, small steps | A key to paste, until the button |
| Agents use their own connections to these tools | Nothing to build | Each agent set up by hand, nothing says which text it read, and no limit by repository |
| Copy documents into the repository | Always readable | Goes out of date, and private text in the code |

## Build order

1. Jira for documents, and **Use the same account**.
2. Notion.
3. Google Docs, with a key.
4. SharePoint and OneDrive.
5. **Let it read this document**, for all five.
6. One Needs-you item when a source refuses the sign-in.
7. The button, Google first (strong; the owner sets up the hosted app's sign-in).

1 to 4 don't wait for each other. Each is tried once with a real account before its guide drops "Can't be connected yet".

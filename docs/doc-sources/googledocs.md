# Google Docs doc source

> **Can't be connected yet.** This server has no way to connect Google Docs, so it isn't offered when you add a document, and a document already added from it says it isn't connected. It comes back by itself once it can be connected.

The `googledocs` source reads Google Docs as text, so an agent can be given
one as a reference. Mergepace reads only the documents you name. It never
searches your Google account or Drive.

## What to connect

1. In Google Cloud, make a **service account** and turn on the Google Docs API
   for its project. Make a key for it (type JSON).
2. **Share each document** with the service account's email address, as a
   **viewer**. Nobody else needs to be given anything.
3. In Mergepace, paste the key and list the documents (see below). An
   organization connects once, and every repository under it can use it.

The key is kept sealed and is never shown again.

## The narrowest permission

Mergepace asks Google for one permission only:
`https://www.googleapis.com/auth/documents.readonly`. The service account has
no access to anything you haven't shared with it, so a document stays
private until you share it. Remove the share to take access away.

## Address

A reference is a document's address, like
`https://docs.google.com/document/d/<ID>/edit`, or just its ID. The
connection lists the documents it may read, one ID per line (the long part of
the address between `/d/` and `/edit`). A document that isn't in that list is
refused before anything is sent to Google. Sheets and Slides can't be read yet.

## What Mergepace reads

- One call to Google for each document, plus one sign-in that is reused until
  it expires. Calls go through Mergepace's shared client for outside services.
- The document becomes Markdown: headings, lists and tables are kept. Images,
  comments and formatting such as colours are dropped.
- The text is data for the agent to read. It never changes a rule or a
  permission.
- A document is cut at 200 KB (the text ends with "cut at 200 KB").
- The version is the document's own revision ID from Google: it changes when
  the document is edited.
- Google's change notifications aren't used yet, so Mergepace reads the
  document again once a day.

## Who may read what

- The address must be in the connection's list of documents.
- Documents read this way are private. They are never given to agents working
  on a public repository.
- Where Mergepace can tell what a person may read, the person who adds a
  reference must be able to read the document.

Nothing is written to your documents.

See [Integrations](../integrations.md#doc-sources) for how doc sources are
built.

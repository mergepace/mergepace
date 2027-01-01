# Google Docs doc source

The `googledocs` source reads Google Docs as text, so an agent can be given
one as a reference. Mergepace reads only the documents you pick. It never
searches your Google account or Drive.

## Connect with Google

A workspace admin connects Google Docs once for the workspace, on
the workspace's **Knowledge** page, under **Documents**:

1. Press **Connect with Google**. Google asks you to sign in and shows its
   own file chooser: pick the documents Mergepace may read (documents only:
   picking a folder doesn't include the files in it).
2. Back on Settings, tick the private repositories that may use them, and
   press **Save**.

Then add a document by its address, under **Knowledge › Documents and skills**
(or **Knowledge › House rules for everyone**). Google isn't listed in
**Browse files and pages**: choosing **Google Docs** there opens the same
**Choose documents in Google** on the workspace's Knowledge page, because
Mergepace may read only what is picked in Google's own chooser. **Choose
documents in Google** picks more; coming back with none changes nothing. The row says whose Google
account Mergepace reads with. If Google refuses that sign-in later (the
account was removed, or its access to Mergepace taken away in Google), the
row says so and a workspace admin presses **Choose documents in Google** to
sign in again.

The connection reads with the account of the person who signed in, so it
stops when that person has no role left in the workspace: their role was
removed on the People tab, or they were removed from the organization on
GitHub (and they don't own it). Mergepace deletes their saved sign-in and
reads nothing more with it. Agents keep the text read before, marked with
the day it was read. The Documents row and Today tell the workspace's
admins, once for the connection, that this person left; an admin presses
**Choose documents in Google** on the row to connect it again with their
own account, which ends it. Someone whose
role only changed keeps the connection, and one made with a key never
stops this way. When Mergepace can't check the person's role just now, it
deletes nothing and reads nothing new until it can.

In a workspace that gives a role to a group of your company sign-in, a
group counts when it is among the groups the person's last sign-in with
the company carried (Mergepace keeps them with their account; while the
company keeps its people in sync, the groups it sent count instead). So
the connection also stops when the company turns that person off, or when
their next sign-in no longer carries the group. While the company keeps its
people in sync, it stops as soon as the company turns the person off,
removes them or takes them out of the group, not only at the next read:
Mergepace finds the person by the GitHub account they linked to their
company sign-in. If they haven't signed in
with the company since Mergepace began keeping groups, it can't tell, so
the connection stays and reads as before.

The chooser is Google's own page: none of Google's code runs on Mergepace's
pages. The sign-in's tokens are sealed, renewed one at a time, and never
shown.

> **Not tried with a real Google account yet.** This way to connect is built
> and tested against a stand-in for Google; it is tried on the hosted service
> once its sign-in with Google is set up.

### For whoever runs the server

The button shows only once the server has a sign-in with Google:

1. In Google Cloud, make an **OAuth client** of type *Web application*, and
   add `https://<your Mergepace address>/auth/docs/googledocs` as its
   redirect address. Turn on the Google Docs API and the Google Drive API
   for its project.
2. Put the client's secret in an environment variable, and list the client
   in the server's file:

   ```yaml
   doc_sign_in:
     - source: googledocs
       app_id: 1234567890-abc.apps.googleusercontent.com
       secret_env: GOOGLE_DOCS_SECRET
   ```

Without it, Google Docs reads **Coming** in the list of documents, and a
service account's key can still be used (below). A connection made before keeps
working.

## With a service account's key

Use this on a server a team runs itself, where there is no sign-in with
Google, or when the team prefers a key. The button comes first: a key needs a
Google Cloud project, which most admins don't have.

1. In Google Cloud, make a **service account** and turn on the Google Docs API
   for its project. Make a key for it (type JSON).
2. **Share each document** with the service account's email address, as a
   **viewer**. Nobody else needs to be given anything.
3. In Mergepace, press **Connect** on Google Docs, paste the key and list the
   documents (see below). Where the row reads **Coming**, open
   `/w/your-workspace/knowledge?open=d6&connect=googledocs` on your Mergepace
   address instead.

The key is kept sealed and is never shown again.

### Changing from one way to the other

A connection is made either with the button or with a key, and the page says
which. Saving a key on a connection made with the button, or the other way
round, replaces the first: Mergepace asks before it does and changes nothing
until you say yes (through the API, send the secret again with
`"replace": true`). **Connect with Google** on a connection made with a key
asks on the page before it goes to Google, and says what it replaces. After
you say yes, the key is deleted only once the new sign-in is saved: if you
stop on Google's page, the key stays and nothing changes.

## When a read says the sign-in couldn't be renewed

If Google is down when Mergepace renews its sign-in, the read says the
sign-in couldn't be renewed just now. Nothing needs setting again: the saved
sign-in is fine, and Mergepace tries again at the next read. Only "can't be
opened" means the saved secret itself is lost; an admin then connects it again.
If Google refuses the renewal, the connection says it was refused, as above.

## The narrowest permission

**Connect with Google** asks for Google's narrowest permission:
`https://www.googleapis.com/auth/drive.file`, only the files you pick in its
chooser. That permission would also allow changing a picked file, but
Mergepace only reads: any other call is refused before it is sent.

With a key, Mergepace asks for one permission only:
`https://www.googleapis.com/auth/documents.readonly`. The service account has
no access to anything you haven't shared with it, so a document stays
private until you share it. Remove the share to take access away.

## Address

A reference is a document's address, like
`https://docs.google.com/document/d/<ID>/edit`, or just its ID. The
connection lists the documents it may read: those picked in Google, or, with
a key, one ID per line (the long part of the address between `/d/` and
`/edit`). A document that isn't in that list is
refused before anything is sent to Google. Sheets and Slides can't be read yet.

## What Mergepace reads

- One call to Google for each document, plus a sign-in that is reused until
  it expires (with Connect with Google, renewed then, one at a time). Calls go through Mergepace's shared client for outside services.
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

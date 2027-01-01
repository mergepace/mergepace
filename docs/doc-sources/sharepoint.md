# SharePoint and OneDrive

Give your agents Word files, pages and text files from Microsoft 365 to read, such
as your team's rules. Add them under **Knowledge › Documents and skills**.
Mergepace reads them as text. The address is the one
in your browser for a document, a page or a folder, like
`https://contoso.sharepoint.com/sites/handbook/Shared%20Documents/Rules.docx`.
Addresses on `*.sharepoint.com` and `onedrive.live.com` are accepted. A short
link (`1drv.ms`) is refused with "Open it and copy the address from your
browser": Mergepace can't tell which site it is on without a call. Addresses with `..`, backslashes or encoded slashes are refused: copy the
address from your browser.

## Connect it

A workspace admin connects Microsoft 365 once for the workspace, on its
**Knowledge** page under **Documents**, and then
adds a document by pasting its address under **Knowledge › Documents and
skills**. You need a Microsoft Entra
app that can read only what you choose:

1. In Microsoft Entra, register an app and make a client secret for it.
2. Give it the narrowest read permission: **Sites.Selected** (then grant it
   read access to the sites you want, and nothing else), or **Files.Read**
   for chosen items. Never a permission that can write.
3. In Mergepace, add the connection (`sharepoint`) with the directory
   (tenant) ID and the application (client) ID, the client secret, the sites
   it may read (one per line, like `contoso.sharepoint.com/sites/handbook`)
   and the repositories that may use it, as in
   [Integrations](../integrations.md#options-and-credentials).

The client secret is sealed when it is saved and never shown again. A
document on a site the connection doesn't list is refused before anything is
sent; a connection that lists no sites reads nothing.

## Pick pages

Pages can be picked by their titles instead of pasting links: see
[Pick pages](pick-pages.md). Mergepace lists the folders, Word files, pages and text files of the connection's sites: one search in each listed site (at most 10), with Microsoft's own search, which an app with read access to a site may use there.

## What Mergepace reads

- Only the documents a level names, and only on the sites the connection lists.
  A call to any other site is refused before it is sent. What is read is
  never given to a repository the connection may not serve, so private
  documents are not served for a public repository.
- **Word files (.docx)** become Markdown: headings, lists and tables are kept;
  images, text boxes, comments and deleted text are dropped.
- **Pages (.aspx)** become Markdown from their text parts.
- **Text files (.md, .txt)** are used as they are.
- **A folder** is read as one document, a heading for each readable file, the
  first 50 files only (the text says when files were left out).
- A document is cut at 200 KB (the text ends with "cut at 200 KB").
- The text is data for the agent to read. It never changes a rule or a
  permission.
- The version is the item's eTag (for a folder, a hash of its files' eTags).

Calls go through Mergepace's shared client for outside services (time limits,
retries that follow Microsoft's rate limits, no private addresses). Nothing is
written to SharePoint or OneDrive.

## How changes are found

Mergepace reads the document again once a day.

**For engineers:** in the API and the settings file this source is `sharepoint`. See
[Integrations](../integrations.md#doc-sources) for how these sources are built.

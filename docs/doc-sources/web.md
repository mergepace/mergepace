# Web pages

Give your agents a public web page to read, such as a style guide. Add it under
**Knowledge › Documents and skills**. Mergepace reads the page as text. There is
nothing to connect.

## Address

An address that starts with `https://`, like `https://example.com/handbook`.
A page that needs a sign-in can't be read, and an address with a user name or
password in it is refused. The address of a page in Confluence, Google Docs,
Jira, Notion or SharePoint is read by that app's connection, never as a web
page. A link to a file on your code host is saved as the repository's file.

## What Mergepace reads

- The page is read through Mergepace's shared client for outside services:
  addresses on a private network are refused, redirects aren't followed, and
  a call that takes too long is given up. For a page that moved for good,
  Mergepace shows the new address and a person takes it with one press.
- The page's HTML becomes Markdown: headings, lists with their numbers, tables,
  links with their address and code blocks with their indentation. Where a page
  marks its main part, only that is read. Menus, headers, footers, buttons and
  scripts are left out. Pages that are already plain text or Markdown are used
  as they are; images and downloads are refused.
- A page with no text isn't added before you say so, and reads **Empty** in the
  list.
- The text is data for the agent to read. It never changes a rule or a
  permission.
- A document is cut at 200 KB (the text ends with "cut at 200 KB").
- The version is a hash of the text: it changes when the text changes.
- A web page can't tell Mergepace when it changes, so Mergepace reads it again
  once a day.

Nothing is written to the page, and Mergepace keeps no secret for this source.

**For engineers:** in the API and the settings file this source is `web`. See
[Integrations](../integrations.md#doc-sources) for how these sources are built.

# Web pages

Give your agents a public web page to read, such as a style guide. Add it under
**Knowledge › Documents and skills**. Mergepace reads the page as text. There is
nothing to connect.

## Address

An address that starts with `https://`, like `https://example.com/handbook`.
A page that needs a sign-in can't be read, and an address with a user name or
password in it is refused.

## What Mergepace reads

- The page is read through Mergepace's shared client for outside services:
  addresses on a private network are refused, redirects aren't followed, and
  a call that takes too long is given up. For a page that moved for good,
  Mergepace shows the new address and a person takes it with one press.
- The page's HTML becomes plain text with a little Markdown: headings,
  list items and paragraphs. Scripts and styles are dropped. Pages that are
  already plain text or Markdown are used as they are; images and downloads
  are refused.
- The text is data for the agent to read. It never changes a rule or a
  permission.
- A document is cut at 200 KB (the text ends with "cut at 200 KB").
- The version is a hash of the text: it changes when the text changes.
- A web page can't tell Mergepace when it changes, so Mergepace reads it again
  once a day.

Nothing is written to the page, and Mergepace keeps no secret for this source.

**For engineers:** in the API and the settings file this source is `web`. See
[Integrations](../integrations.md#doc-sources) for how these sources are built.

# Pick pages instead of pasting links

For Confluence, Jira, Notion and SharePoint, nobody needs to paste a link:

1. Under **Knowledge › Documents and skills**, press **Browse files and
   pages**.
2. In **Where is it?**, choose the app. Mergepace lists the pages the
   workspace's connection may read; a search looks for their titles once you
   stop typing.
3. Tick the ones agents should read and press **Add what is ticked**. What
   agents already get says so. Mergepace reads each one first: when one can't
   be read, it says which and why, and nothing is saved until you press **Add
   the others** or **Add anyway**.

- Only someone who may add a document to the repository can list them, and
  only for a private repository the connection serves.
- For the whole workspace, open **Documents** on the workspace's
  **Knowledge** page: **Add from your apps** lists the pages the workspace's
  own connection may read, with the same search. Only someone who may change
  the workspace's rules can list them.
- The titles are shown to you alone and never logged. A page you add is
  listed by its own title, which you can change in its panel.
- A page outside the connection's scope is never listed, whatever the app
  answers.
- When the app doesn't answer, the list says so; **Paste an address** is
  still there.
- When the app isn't connected for the repository, the list offers
  **Connect** (for someone who may change the repository's rules) in a new
  tab, and reads again when you come back. What you ticked stays.
- Google Docs isn't listed: choosing it opens Google's own file chooser
  ([Google Docs](googledocs.md)). On a server where **Connect with Google**
  isn't set up, it isn't offered.

## Paste a link to an app that isn't connected

Paste the page's link in **What should agents know?** (or under **Paste an
address**). When the page is in Confluence, Jira or Notion and your workspace
hasn't connected that app for the repository, Mergepace says so and asks only
for the app's key (and, for Atlassian, the account's email): the site and what
may be read come from the link. **Connect … and add it** tries the key, connects
the app for this repository and adds the page. When it can't work, nothing is
saved, what you typed stays, and it says what to change.

- When the app shares an account that is connected already (Confluence and
  Jira on one Atlassian site), or is connected and only has to be let for this
  repository, there is nothing to type.
- Only a person who may change the workspace's settings can. Anyone else reads
  who to ask.

What each app lists: [Confluence](confluence.md#pick-pages),
[Jira](jira.md#pick-pages),
[Notion](notion.md#pick-pages), [SharePoint](sharepoint.md#pick-pages).

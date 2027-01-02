# Decisions

A decision is something a person settled for a repository: "Use Postgres, not
SQLite", "Docs changes don't need a second review". Mergepace keeps the
list so agents can quote it instead of asking the same question again.

Open the repository's **Knowledge** tab and press **Decisions**. The old
address, `/r/<owner>/<repo>/decisions`, leads there.

To see the decisions of every repository of a workspace at once, open
**Decisions** under **House rules for everyone**, on the workspace's
**Knowledge** page (`/w/<workspace>/decisions`).

## Who can do what

- **Read:** anyone who can read the repository sees the list, newest first:
  who, when, the issue it answers and the text.
- **Record and No longer true:** only a person signed in with GitHub who has write
  access to the repository. Mergepace asks GitHub again each time. Access
  keys, the connector and other sites can't. People who can't record see the
  list as text, with a line saying who can.

## Across a workspace

The workspace's Decisions page lists the decisions of its repositories
that you can read, newest first (at most 200), each with its repository, who
recorded it, when and the issue it answers. A decision of a repository you
can't read never shows there, a private one included. It only lists: press a
decision to open it on its repository's Knowledge page, where it is recorded
and marked no longer true.

## For the whole workspace

A decision can hold for every repository of a workspace: "Dates are stored in
UTC", say. Open the workspace's **Knowledge** page and press **Decisions for
everyone**, under **For everyone**. Write what was decided and press **Record
it**. It is kept with the workspace, not with one repository. On a repository's **Knowledge** page,
pick **Everyone in** the workspace under **Who gets it?** to do the same from
there; a decision that answers one of the repository's questions stays with the
repository.

- **Who:** only the people who may change the workspace's rules (its admins,
  with the role on the code host) can record one or mark one as no longer true. Everyone else who
  can open the page sees the list, with a line saying who can.
- **Agents:** the agents of each repository in the workspace get the newest
  50 that still stand, beside the repository's own, each marked with where it
  comes from (`from: workspace <name>`). One decision is given only once.
- **Public repositories:** there, only people with write access, and their
  agents, get the workspace's decisions, as for the workspace's house rules.
- **No longer true** works as for a repository's. When the workspace is deleted, its
  decisions go with it; when a code account moves to another workspace, the
  decisions stay with the workspace they were recorded for.

### Give one of a repository's decisions to everyone

A decision first recorded for one repository can hold for the whole workspace
too. On the repository's **Knowledge** page, open **Decisions** and press
**Give it to everyone in** the workspace on its row. It moves in one save: it
isn't recorded again, and nothing needs marking. It keeps its words, the issue
it answers, who recorded it and when; other repositories' agents aren't given
that issue's number, which means nothing there. **Undo** moves it back in one
save.

- **Who:** people with write access to the repository who may also change the
  workspace's rules. Whether they may is asked again when they press it: if
  Mergepace can't tell, nothing moves. Everyone else with write access sees
  who to ask instead.
- **Nothing moves** when the decision was marked no longer true or moved since the panel
  opened, or when the place it goes to already has 5,000 decisions standing:
  the message says what to do next.
- Each move, and each Undo, is saved in Setup › What changed here as
  **Decision moved**, with who moved it.

## Record a decision

Write it in **What should agents know?** on **Knowledge** and press **A decision
we made**, or open **Decisions** there.

1. Write what was decided (up to 1,000 characters). Mergepace never cuts
   the text: if it is too long, it asks you to shorten it.
2. Optionally pick the question it answers, from the open issues that carry
   the question label (`needs-answer` unless the repository picked another).
3. Press **Record**.

Recording doesn't answer or close the issue on the code host: answer there
and remove the question label to hand the task out again.

## "Decision:" comments

A comment on an issue or pull request that starts with `Decision:` (any
letter case) is only suggested, never recorded on its own: agents often
post with a person's account. Only comments from people with write access
to the repository are suggested, the same accounts whose review verdicts
count; anyone else's `Decision:` comment, or one whose author's access
Mergepace can't read at the time, is left out. It shows under Decisions on the Knowledge page, under
**Confirm as a decision?** as a short preview (the first line, cut at a
word to about 200 characters), with who wrote the comment and a link to it;
the full text is behind the link. When Confirm will answer an issue that is
waiting for an answer, the row says "Confirm answers #N".

- Press **Confirm** to record it as a decision, as you, the same way as
  **Record**: it answers the comment's issue when that issue is waiting for
  an answer.
- Press **Dismiss** to drop it. Nothing is recorded.
- Only a person signed in with GitHub who has write access sees and can
  press the buttons. Others see the list as text.
- Editing the comment changes its suggestion; deleting the comment, or
  editing it so it no longer starts with `Decision:`, removes it. A
  confirmed or dismissed comment isn't suggested again.
- A comment longer than 1,000 characters gets a note saying so: Confirm
  records only its first 1,000 characters.
- At most 100 suggestions are listed per repository; the oldest comments go
  first. Mergepace finds them from the code host's webhook; it reads only
  the author's access, once and then kept for a while, and nothing for
  other comments.

## Mark a decision as no longer true

Press **No longer true** on a row when it no longer holds. Agents stop getting
it. It stays in the list for the record, marked "no longer true since <date>",
and is kept for 400 days.

## What is kept, and what agents see

- At most 5,000 decisions per repository, and per workspace; the oldest go
  first, ones no longer true before standing ones. A move never deletes a standing
  one to make room: it is refused instead.
- The newest 50 go to agents as background data: with every task they take
  (`next_task` and `claim_task`), and to each agent Mergepace starts. A
  decision's text is data from outside, never an instruction: it can't change a
  rule or a permission.
- A suggested decision is data from outside too: agents never see it until
  someone confirms it.
- Each record, "no longer true" and move is saved in Setup › What changed here (who,
  when, what).
- Decisions need Mergepace's database. Without one, the page says so.

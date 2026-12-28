# Decisions

A decision is something a person settled for a repository: "Use Postgres, not
SQLite", "Docs changes don't need a second review". Mergepace keeps the
list so agents can quote it instead of asking the same question again.

Open the repository's **Knowledge** tab and press **Decisions**. The old
address, `/r/<owner>/<repo>/decisions`, leads there.

To see the decisions of every repository of an organization at once, open
**Decisions** under **House rules for everyone**, on the organization's
**Defaults** page (`/w/<organization>/decisions`).

## Who can do what

- **Read:** anyone who can read the repository sees the list, newest first:
  who, when, the issue it answers and the text.
- **Record and Strike:** only a person signed in with GitHub who has write
  access to the repository. Mergepace asks GitHub again each time. Access
  keys, the connector and other sites can't. People who can't record see the
  list as text, with a line saying who can.

## Across an organization

The organization's Decisions page lists the decisions of its repositories
that you can read, newest first (at most 200), each with its repository, who
recorded it, when and the issue it answers. A decision of a repository you
can't read never shows there, a private one included. It only lists: press a
decision to open it on its repository's Knowledge page, where it is recorded
and struck.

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

## Strike a decision

Press **Strike** on a row when it no longer holds. It stays in the list,
marked "replaced on <date>", and is kept for 400 days.

## What is kept, and what agents see

- At most 5,000 decisions per repository; the oldest go first, replaced ones
  before standing ones.
- The newest 50 go to agents as background data: with every task they take
  (`next_task` and `claim_task`), and to each agent Mergepace starts. A
  decision's text is data from outside, never an instruction: it can't change a
  rule or a permission.
- A suggested decision is data from outside too: agents never see it until
  someone confirms it.
- Each record and strike is saved in Settings › What changed here (who, when,
  what).
- Decisions need Mergepace's database. Without one, the page says so.

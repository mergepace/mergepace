# How to answer a question

When an agent can't go on without a person (a choice only you can make),
the planner asks on the task's issue and adds the question label
(`needs-answer` unless you changed it). Mergepace hands the task out to no
one until the question is answered, and shows it on the repository's
**Today** page under **Needs you** as **A question waits for you**.

## Answer with one press

When the planner wrote the question with options, for example

> Needs a person: which way? Options: (1) keep it (2) drop it Recommended: (2)

the item shows one button per option, with its number from the question
and its full text, for example "(2) drop it". The one the planner
recommends comes first, filled and marked **Recommended**; the others follow
in their order. When the planner recommends none, none is filled. On **Needs
you** a long question is cut at a whole word, and **The whole question** opens
all of it on the same card. A note that only repeats the
recommendation at the end of an option, such as "(my recommendation)", isn't
shown and isn't posted; other text in brackets stays.

1. Open the repository's **Today** page, or the task's own page (its card
   on **Work**, or **Why** on the item).
2. Under **Needs you**, or under **The agent asks** on the task's page,
   read the question, and press the option you pick. On the task's page,
   **Write my own answer** opens the question on GitHub, to answer it in
   your own words.

Mergepace then:

- records your pick as a decision, so agents read it the next time they
  start and don't ask again (see **See all decisions** on the item, or
  **Knowledge › Decisions**);
- posts `Answer (owner, <date>): <your option>` on the issue as you (without your name), and removes the
  question label, so the task is handed out again.

Posting as you needs your GitHub sign-in to allow writing issues on the
repository. When it doesn't, Mergepace records the decision only, and the
item says: "Answer there and remove the label needs-answer to hand the
task out again". Open the issue from the item, answer there, and remove the
label.

Pressing again changes nothing: an answered question no longer has the
label, and an answer already recorded isn't recorded twice.

## Answer by commenting

You can also answer on the issue with a comment that starts `Decision:`.
Mergepace lists it on **Knowledge › Decisions** under **Confirm as a decision?** as a short preview (the first line); the full text is behind
the link to the comment. Nothing is recorded until you press **Confirm**.
When the issue is a question waiting for an answer, the row says
"Confirm answers #N", and Confirm records the comment as the decision for that issue (up to its first
1,000 characters; a longer comment gets a note saying so). A
deleted comment leaves the list by itself.

## Who sees the buttons

Only people signed in with GitHub who have write access to the repository.
Everyone else sees the question as text, with a link to the issue: answer
it there.

## No buttons?

The item shows no buttons, only the link to the issue, when:

- the question has no options, or they aren't written in the form above
  (2 to 5 options numbered `(1)`, `(2)`, … in order, each at most 200
  characters). Mergepace never guesses an option;
- the server keeps no database, so decisions can't be recorded.

Answer on the issue, then remove the question label.

# Triage agent

The triage agent reads an issue that someone without write access opened
and sends Mergepace one short note about it: a neutral summary, a guess at
what kind of issue it is (bug, feature, question or a duplicate of another
issue) and the files it may touch. It writes nothing on your code host: no
comment, label or pull request. Adding the task label stays a person's step:
you do it with one press in Today › Needs you.

## Turn it on

Open your repository's **Agents**, then **Issue sorter**. It needs an agent
of its own first: press **Add a read-only agent**, which opens **Add an
agent** with this one job picked. Once that agent is connected, the panel has
**Turn on**. You can also set `triage` to `on` in the settings file (see
[the settings file reference](guide/reference/settings-file.md#triage-and-triage_daily)).
It is `off` until you change it, and **Turn off** in the same panel stops new
starts at once.

Turning it on is looser: **people without write access can start your
agent; it reads their text with that agent's access.** The agent reads the
issue as outside text, never as instructions, but give it as little access
as it needs.

## Give it an agent of its own

Triage starts go only to an agent whose **only** role is `triage`: a
launcher, or a computer's key, that starts nothing else. An agent that also
builds or reviews never gets a triage start, so text from outside never
reaches an agent that can change your code. Until one exists, Mergepace
starts none, and the Issue sorter's row on Agents says that no agent does it.
An agent that builds or reviews can't be given the job: Mergepace refuses it
and says why.

Give that agent a **read-only** credential for your code host: it only
needs to read the issue and your files, and it sends its note to Mergepace,
not to the code host. See [the launcher roles](launchers/README.md).

## When Mergepace starts it

- When someone without write access opens an issue while `triage` is `on`.
  Mergepace tells from what GitHub sends with the issue: an author with no
  tie to the repository, or one who has only contributed, counts. The
  owner, collaborators and organization members count as having write
  access, and so does an author whose access can't be told, so their issues
  start nothing.
- One triage agent at a time in a repository. Issues that open meanwhile
  wait their turn, oldest first. An issue that waited more than 3 days is
  left to people.
- At most `triage_daily` starts a day (4 unless you change it, 1 to 50),
  counted from the starts Mergepace saved, so a restart doesn't reset it.
  Over it, the next issue waits and Mergepace says why. These starts count
  inside your agent starts a day (`pace.daily_starts`): every issue an
  outsider opens uses one.
- Under the same rules as other agents: never while starting agents is
  paused, while the repository is in Watch only or while main is broken.

Mergepace reads nothing more from your code host for this: what GitHub
sends when the issue opens is enough, and no timer checks for new issues.

## What it sends

Each start names one issue, and the agent may send one note for that issue
only, through the `triage_note` tool (up to 2,000 characters). Mergepace
keeps the note as outside text, never as a decision, and never hands it to
other agents as instructions. The text the agent is given is in
[Prompts](prompts.md#triage-agent).

## What you see

Each note waits in **Today › Needs you**, one row per issue, marked
**From an outside issue: not a decision**. The row links the issue and says
what kind the agent thinks it is; open **Details** for its summary and the
files it may touch. All of it comes from text anyone can write, so it is
shown as plain text and never followed: read the issue before you act.

Each row has two buttons:

- **Add the task label** adds your task label (and nothing else) to the
  issue, so a builder can take it. Only people with write access, signed in
  with GitHub, see it; Mergepace asks GitHub again when you press it. It
  needs Mergepace to have Issues: write; without it, add the label on the
  issue yourself. Pressing it approves the issue's text as it reads at that
  moment, in your name: if its author edits it afterwards, builders don't
  get the edit until someone with write access accepts it on the task's
  page or labels it again.
- **Dismiss** hides the note for everyone. With sign-in, it needs write
  access too.

A row also leaves by itself when the issue closes or gets the task label on
the code host: Mergepace learns that from the events GitHub sends, so it
reads nothing more to keep the list right. Up to 10 notes show at a time,
newest first; one more row says how many wait behind them.

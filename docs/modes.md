# Modes: what Mergepace does in a repository

Each repository has a **mode**. It says how much Mergepace does there:

| Mode | Hands out tasks | Starts agents | Merges |
| --- | --- | --- | --- |
| **Watch only** | no | no | no: it shows what it would have done |
| **Hand out work** | yes | yes | no: people merge |
| **Full** | yes | yes | yes, what the [merge rules](merge-rules.md) allow |

On the Merging page the same three choices read **Nobody, only watch**, **People** (agents get tasks, a person merges each change) and **Mergepace** (agents get tasks, and Mergepace merges what your rules allow).

A repository nobody has set a mode for is in **Full**, as before modes
existed. The exception is a repository new to Mergepace, with no saved
settings, no events and no claims yet: it starts in **Watch only**. That is
every repository the GitHub App is installed on or added to, whether you chose
one or all of them, and, on a server with a GitHub token instead of the GitHub
App, one that a webhook or an agent names for the first time. A mode picked on
its workspace counts instead, and a repository where GitHub already requires
Mergepace's check keeps **Full**, as the check would hold nothing in Watch only. When GitHub can't
say whether it requires the check, the repository starts in **Hand out work**:
the check keeps its verdict, and nothing merges by itself. Setup's last card, **Agents take
tasks**, then asks: **Let agents take tasks now** sets **Hand out work**, and
**Just watch first** keeps **Watch only**. A mode Mergepace can't read (for example while it can't check the
repository on GitHub) counts as **Watch only** until it can: nothing is
handed out, started or merged, and the merge rules check is left as it was,
never made neutral.

Whoever runs the server can set a mode for every repository with `mode:` in
the server's own `.mergepace.yml` ([settings file](guide/reference/settings-file.md#mode)).
A repository that hasn't picked a mode is then in that one instead of
**Full**. With `lock.mode` set to `stricter`, a repository can only pick that
mode or a stricter one, and one that saved a looser mode runs in the
server's; with `locked`, every repository runs in the server's mode. Picking
a mode the lock doesn't allow says so, and nothing changes.

## Watch only

Mergepace reads and decides everything, and acts on nothing:

- `next_task` and `claim_task` answer `wait` with `why` `watch_only`. Agents
  stop there.
- No agent starts: a launcher's **Test** starts nothing either, and the
  dispatcher records the hold as `watch_only` (the launchers list says
  `"starts_held": "watch_only"`).
- `can_merge` never says yes, and Mergepace merges nothing.
- **Claims.** Claims held by agents that were started and then stopped
  calling Mergepace stay held while the repository is in Watch only. They are
  released once it leaves Watch only.
- **The check is neutral.** The merge rules check still runs on every pull
  request, but its result is *neutral*, titled "Watching only: it would
  merge" or "Watching only: it would wait", with what it would say otherwise
  under **For engineers**. GitHub counts a neutral check as passing, so it never
  holds a merge.
- **"Would have" events.** Each decision Mergepace would have acted on is
  recorded once each day (UTC) as a "Would have" event: "Would have merged #12 (rule:
  Small changes)", "Would have started a reviewer for #14", "Would have given
  #31 to a builder". Every 5 minutes it looks at the repositories in Watch
  only (up to 200 at a time) for the agents it would have started.
  A pull request Mergepace's check would hold is recorded as "Would have
  held #N: <why>", with the reason the check gives ("the rule “Risky files”
  needs a person's approval"). One that only waits for its tests to finish
  isn't: it is decided when they do.
- **"What Mergepace would have done".** The repository's Report shows this
  section while it is in Watch only, and for 7 days after it leaves it while
  there is something to compare with what happened. At the top are the
  totals: the merges Mergepace would have made, how many of them people
  merged too, and the time that would have saved (from when it would have
  merged to the merge). Below, each decision (the newest 50) with
  what happened next: "a person merged it", "an agent merged it" (or "it was
  merged" when Mergepace doesn't know who), "a person merged it anyway" or
  "an agent merged it anyway" (and "… and main broke" when main broke too),
  "it merged after Watch only ended", "it was closed without merging" or
  "not merged yet". A pull request held more than once shows the last reason
  before it merged, and one the rules allowed by then isn't listed as held. Pick 3, 7 or 14 days at the top of the Report, then **Changes merged**.
- **Turn on, on Today.** While the repository is in Watch only, Today's
  **Needs you** has **Turn on** for admins. It asks on that page: it lists
  what gets looser ("Looser: …") and changes nothing until you confirm. It
  goes back to the mode the repository was in before Watch only; a new
  repository, or one where the server's settings don't allow **Full**, goes
  to **Hand out work**. What was saved shows there with **Undo**. Other people
  with write access see that an admin turns it on.
- **Turn Mergepace on from the Report.** While the repository is in Watch
  only, admins see **Turn on** under that section (filled after a day of
  watching). It opens **Who merges** on the **Merging** page, where you
  pick the mode; it first lists what gets looser ("Looser: …") and waits
  for your yes. Other people see "Only the repository's admins can turn
  Mergepace on."

You can't switch to Watch only while GitHub requires Mergepace's check:
people couldn't merge as they expect. Turn the required check off first
(on GitHub, the repository's **Settings › Rules**: disable or delete the
Mergepace merge rules ruleset), then pick Watch only again.

## Hand out work

Tasks are handed out and agents start, as in Full, but nothing merges
through Mergepace:

- Mergepace's own merging is off.
- `can_merge` answers "People merge in this mode", and the builder's text
  says never to merge ([prompts.md](prompts.md), "Builder in Hand out work").
- The merge rules check works as in Full: it reports and, if GitHub requires
  it, holds people's merges.
- If an agent's account (the one that opened the pull request, or one listed
  in `agents.authors`) merges an agent's pull request anyway, Mergepace
  records it and alerts the people with write access: "An agent's account
  merged #N in owner/name while people merge."
  If Mergepace missed that merge's webhook, it still flags it the next time
  it reads the pull request, as long as that is within 24 hours of the merge.

## Full

Mergepace hands out tasks, starts agents and merges what the merge rules
allow ([merge-rules.md](merge-rules.md), "Mergepace merges").

## How to switch

An admin picks the mode on the repository's **Merging** page, under **Who
merges**. A stricter mode (towards Watch only) is saved at once. A
looser one first lists what Mergepace will now do ("Looser: …") and waits
for your yes. While Mergepace can't check the repository on GitHub, only a
stricter mode can be picked. Keys and agents can't change the mode.

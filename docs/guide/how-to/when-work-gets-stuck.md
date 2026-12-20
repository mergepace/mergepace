# When work gets stuck

Sometimes work stops: a task nobody takes, a pull request that stays red, a
connection whose runs end at once. Mergepace notices, works out why, and
either tells you or fixes what is safe. You choose which.

## What happens, in order

1. **Rules.** Mergepace's own rules name what is stuck and try their
   usual fix. This is always on and costs nothing.
2. **Recovery.** If the work is still stuck after **Recover after** (30
   minutes unless you change it), Mergepace asks a **helper** what is wrong
   and what to do first. It checks the answer against its own facts, then
   tells you or does one safe step, as your mode says.
3. **You.** When recovery may not act, can't tell, or its step didn't help,
   a person gets the cause and one button.

Recovery looks at a repository at most once at a time, and many stuck
things with one cause (main red holding ten pull requests) make one
check.

## Choose a mode

| Mode | What it does |
|---|---|
| **Off** | Rules only. |
| **Tell me** (the default) | A Needs-you item and a message with what is stuck, why, and one button. Nothing is done for you. |
| **Fix what's safe** | Recovery does one safe step, then tells you what it did. Choosing it first lists what gets looser: you confirm. |

A value Mergepace can't read counts as Tell me, never Fix.

Set it in the `recovery` section of the settings file: see
[Settings file](../reference/settings-file.md#recovery). An organization
sets it for all its repositories; a project or repository can change it
unless a level above locks it.

## Choose a helper

| Helper | What it is |
|---|---|
| **Rules only** (the default) | No model. The message is the rules' own words. In Fix, the step runs only when exactly one applies. |
| **The hosted model** | A model the hosted service provides, counted in your plan's monthly checks (below). Not offered on a self-hosted server unless its admin sets one: see [Hosting](../../hosting.md#the-servers-own-model-for-recovery). |
| **Your own model key** | A model you pay for. Add it as a model connection: see [Model connections](../reference/model-connections.md). |
| **Your own agent** | Your own agent connection, started for one question. It answers with `recovery_answer`. Coming: until it ships, choosing it falls back to the rules. |

With no helper that can answer (none chosen, a key that fails, no checks
left, an answer that doesn't fit), recovery tells you in the rules' own
words, so stuck work is still reported.

### Checks on the hosted service

Each answer from a model is one **check**.

- **Free** has no hosted model checks. Use your own key, or rules only.
- **Paid plans** include a monthly number of hosted checks; your plan page
  shows yours.
- When the month's checks are used up, recovery uses the rules' own words
  and says why. To keep a model helping, add your own key.
- Your own key has its own monthly limit (`recovery.checks_a_month`, 300
  unless you change it).

## What the helper sees, and never sees

It sees a short case built only from Mergepace's own facts:

- what is stuck, as kinds and numbers (task and pull request numbers), and
  since when;
- holds and tries used, how recent runs ended and how long they took, when
  claims last called in;
- whether main is green or red, pace and limits, and connections by kind
  and number, never by name;
- the safe steps that apply now, each with its target.

It never sees titles or text of issues, pull requests or commits,
comments, review text, CI logs, file contents, people's names, email
addresses or secrets. Outside text can't reach it, so nothing hidden in
that text can steer it.

## The Stuck line

Where stuck work shows, the line reads like this:

> Stuck. Suggested by the hosted model: "Main is red because a flaky test
> failed twice." Mergepace did: updated PR #12. Already tried: update_branch
> PR #12.

- **Suggested by …** is the helper's words, in quotes, cut at 300
  characters. It is shown as text, never as a fact, and makes no links.
- **Mergepace did: …** appears only when a safe step ran.
- **Already tried: …** appears when the same thing is back: Mergepace never
  repeats a step on the same condition.

## The safe steps

Each is something a person with write access can already do with a button.
It runs through the same checks as that button, and Mergepace checks the
facts again just before it runs. In **Fix**, a step runs only when the
helper says it is sure; a less sure answer tells you instead.

| Step | What it does | Limit |
|---|---|---|
| `hand_out_again` | Hands a set-aside task out again | Once per task a day |
| `pause_connection` | Pauses a connection whose last 3 runs ended at once or never called in | Once per connection; you resume it |
| `update_branch` | Brings a pull request that is red only because it is behind up to date | Once per head; only where branch updates are on |
| `run_again` | Runs a cancelled or unfinished check again | Once per head |
| `start_fixer` | Starts one fixer, using one of the pull request's remaining tries | Once per head a day; never adds a try |
| `recheck_merge` | Checks a green, approved pull request's merge again | Once per head |
| `ask_person` | Tells you and does nothing | Always |

Recovery takes at most **10 actions a day** in a repository (change it with
`recovery.actions_a_day`, 1 to 50).

**Never done, whatever the helper says or the mode:** merge, approve,
close, comment, push, edit a task or issue, change a setting, rule, limit
or permission, resume a paused connection, end a merge stop, or delete
anything.

## Turn it off

Set `recovery.mode` to `off`: rules only, as before. To keep recovery but
stop any model, set `recovery.helper` to `rules`. To stop only the
actions, set `recovery.mode` to `tell`.

## Related

- [Model connections](../reference/model-connections.md)
- [Settings file › recovery](../reference/settings-file.md#recovery)
- [How to pause one agent](pause-one-agent.md)
- [Troubleshooting](../troubleshooting.md)

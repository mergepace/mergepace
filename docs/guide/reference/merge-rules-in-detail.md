# Merge rules in detail

Every detail. For the short version, read [How to set merge rules for a solo owner](../how-to/set-merge-rules-solo.md).

If you are the only person who can approve on the code host, your agents'
pull requests are opened under your account, so you can't approve them
yourself. Pick rules that don't ask for an approval you can't give.

If you pick your team under **Team › Advanced › Who works here**, Mergepace sees that
nobody else can approve and recommends **Small team** rather than
**Just me**: a reviewer agent approves your agents' pull requests
instead of you. If the only reviewer you have is a routine that can't
approve yet, the same line tells you to set the account the routine runs
as on **Team**. Press **Save**, then add the reviewer it lists under
**What this repository needs**.

When nobody else can approve, Small team and Full team also give risky
files and open security alerts to a reviewer agent, since a person other
than you can't approve them here: the same choice as **Use a reviewer agent
for risky files** on **Rules**. That is looser than asking a person, so the
list before **Save** shows it as a **Looser:** line first, and nothing
changes until you press **Save**. Once someone else can approve, picking
the team again puts risky files back on a person.

If your rules were saved before this and still ask a person for risky
files, **Who works here** says so and offers **Use a reviewer agent for risky
files**, with its **Looser:** lines first. Nothing changes until you press
it. On **Rules**, pressing the answer that is already on shows the same
offer.

## What the rules ask

Open **Rules** on the repository. The page shows the rules in plain
words and what each choice means for your open pull requests.

- **Tests** always come first: failing or missing tests block the merge.
- **Risky files** (sign-in, keys, merge rules, CI files) need an
  approval.
- **Everything else** follows the rule you pick.

A fix for an error in your app always needs an approval (a reviewer agent's
or a person's), even where your rules let agents merge it on their own:
anyone who uses your app can cause an error and choose part of its text, so
such a fix never merges with nobody looking. Rules that ask for more still
win. When Mergepace can't tell whether a task came from an error, it counts
as one that did. The merge check says so in one sentence.

## Pick an answer

The top of **Rules** asks one question with three choices, **Careful**,
**Balanced** and **Fast**: they are the second, third and fourth answers
below. A looser one lists every **Looser:** line under the choices and waits
for **Use it**. The picture under them, **What happens to each change**, shows
the gates for the choice in force. A new choice keeps who reads risky files:
a person, or a reviewer agent. When only you can approve pull requests, a
person never could, so the question says that a reviewer agent does.

For all four answers, open **Customize ›
When agents' pull requests can merge** and press **Change who may merge** (or **See every choice**, shown when none of the three is
in force): it opens **Change who may merge**. Pick one of the four answers
there. The answer marked **Recommended**
is the default. With the mouse, an answer saves at once unless it's looser
than what's saved. With the keyboard, move through the answers with the arrow
keys (nothing saves while you move), then press **Pick the selected choice**.
A looser answer lists every **Looser:** line and your open pull requests
first, and waits for you to press **Use it**.

- **Only people approve**: nothing merges on an agent's own; a person
  approves each pull request. Right when you have a second approver.
- **Careful** (Recommended): changes only to docs and
  Markdown files, up to 300 lines, merge on their own; a reviewer agent
  approves the rest. A change to files outside its task's Paths goes to a
  reviewer agent first, even a docs change.
- **Balanced**: changes of 300 lines and 15 files or
  fewer merge on their own; a reviewer agent approves the rest. A change to
  files outside its task's Paths goes to a reviewer agent first.
- **Fast**: agents merge once tests pass, except
  for risky files, which need a person's approval. A change to files outside
  its task's Paths goes to a reviewer agent first.

## Set for you

**Set for you** is under **Rules › Customize**, below the folds. It
shows what Mergepace worked out from your repository, and whether Mergepace
merges. How many agents may work at once and how many agents start a day
are set on the **Team** tab, under **How many agents at once?**; the page
shows them in one line with a link there. Above it, each part of Customize is
a fold that says what it is set to while it is closed: **Merge safety**
(reviewer accounts, agent checks) is one, and the rest of the settings are
under **More** (a link to a part opens the fold it is in). There is nothing to type. Each choice saves as
soon as you pick it. If a choice makes things looser (more agents, or
turning **Mergepace merges** on), the page lists the **Looser:** lines
first and waits until you press **Use it**.

## Customize your rules

Need a rule that none of the sets has? Open **Rules › Customize › Rules
for some folders**. Customize is the one place where rule
lines change. There you change the lines one by one: pick
each line's condition and what happens, and add, remove or move lines.

Every number there has **−** and **+** around it: press them, use the arrow
keys, or type a number. Its range is shown beside it. A size part (**at most
N lines** or **files**) takes 1 to 1000000; to have no limit, remove that
part with its **×** button. For **reviewer agents approve** and **people
approve**, the number beside them is how many: 1 to 5 reviewer agents, 1 to
10 people. A number out of range shows an error beside it and nothing is
saved.

Saving there works like the sets. A change that is the same or stricter
saves at once. A change that is looser first lists the **Looser:** lines
under **Before you save**, and nothing is saved until you press **Use it**.
Each line whose pull requests could now merge more easily gets its own
**Looser:** line, and so does **Everything else**: removing several lines
at once lists every one of them, with the easiest outcome its pull
requests can now get.

If you have no second approver, a rule that asks for a person can never
be met. The page says so where it matters: answers that need a person say
they need "1 person other than you, and nobody else can approve here
yet", picking one warns you first, and Customize shows the same note. It
offers **A reviewer agent** or adding a reviewer account. Pick one of
those.

Mergepace's list of risky files grows over time. A **Risky files** line
saved with a copy of the list from before it grew doesn't cover the
patterns added since. **Today › Needs you** then shows one item, such as
"3 risky-file patterns aren't covered yet", with the new patterns under
**Details**, and Customize marks the line the same way ("3 new risky
patterns since you saved"). For an admin, the item has two buttons:

- **Add them**: the line follows the risky-files list from now on, so
  patterns added later are covered too. Every pattern the line had is
  kept. It only makes the rule stricter, so there is no **Looser:** step.
  When the rules come from the server or the workspace, the
  button is **Add them here**: it saves them as the repository's own, so
  the repository stops following them. An admin there can
  add them instead, for every repository that follows it.
- **Not these**: your line stays as it is, and the item goes away. You're
  asked again only about patterns added after that.

Others see the item without the buttons, with a link to **Rules**.

The same goes for any **Save** on Customize: while the repository follows
rules from above, the first **Save** saves nothing and says that saving
makes them the repository's own. Press **Save** again to go ahead.

Risky files and open security alerts can get a reviewer agent instead of
a person. When they get 1 reviewer agent, the **Risky files** line on
**What's on now** says why:

- While only one account can approve here, it says so: 2 reviewer agents
  could never both approve, so 1 is the most that works. Press **Add a
  reviewer account** to add a second one.
- Once a second reviewer account can approve (a trusted reviewer account,
  or an agent with its own reviewer key), the line offers **Use 2 reviewer
  agents for risky files**. Pressing it saves at once, since it only makes
  merging stricter. Both reviewer agents must approve a pull request that
  changes a risky file or has a security alert open.

**Recent changes** names what risky files got before and after a change
(for example "Risky files and open security alerts: 2 reviewer agents → 1
reviewer agent"), and adds "and other lines changed" when more changed at
the same time.

A rule saved with a file pattern Mergepace can't read (an unclosed `[` or
a trailing `\`) lets no pull request merge until it is fixed. **What's on
now** marks that rule **This pattern can't be read: fix it**, with the
pattern. Press **fix it** to open that rule on Customize, then correct or
remove the pattern and save. A **Needs no tests** pattern that can't be
read is marked the same way; it is set in `.mergepace.yml`
(`merge.needs_no_tests`), so fix it there.

## When the workspace sets the rules

A repository follows its workspace's merge rules until it saves its own. Each
line of **What's on now**, and each **Merge safety** row, has a label only where
it matters: **Changed here**, **Set by the workspace** or **Fixed on this
server**. The line at the top of **Rules** names every workspace default this
repository changes.

The workspace's **Rules** tab shows the rules set there, in the same words. A
repository that saves its own rules uses those instead, so its own **Rules**
page is where to see the rules it uses. While the rules are this server's
built-in ones, the workspace's page also says that a repository where nobody
else can approve gives risky files and open security alerts 1 reviewer agent
instead of 1 person.

- **Set by the workspace**, or **Fixed on this server**: the rules show as
  text, with who can change them, and **Change who may merge** and **Advanced
  rules** aren't offered. Rules this repository saved before are kept, and
  apply again once repositories may change them.
- **Changed here · only stricter**, or **May only be made stricter**: the
  workspace lets this repository make the rules
  stricter, not looser. On **Change who may merge**, a looser answer is
  refused and nothing is saved; the page says which answers you can pick, or
  whom to ask to change the workspace's rules. The same goes for a **Needs no
  tests** change, an **Undo** and a **Restore** on **Recent changes**: when
  the rules saved here are looser than the workspace's, they are refused in the
  same words, never shown as saved. Rules written in **Customize**
  save, and the page then says where the workspace's rules decide (for
  example "Where these rules are looser, workspace acme's rules
  decide."), with the lines that may be looser. Pull requests are
  always decided by the workspace's rules too, so a save here never lets more
  merge than they allow.

With this server's minimum on, failing tests block every merge, even when
your own lines in Customize put another line before the tests line.

## Trust your own CI's status

Mergepace ignores a green status posted by anyone who wrote or committed in
the pull request, your agents' accounts too, so an agent can't mark its own
work as passed. If your CI posts its status with the same account your agents
use (for example a self-hosted CI that posts with your token), its green
never counts and pull requests wait.

On the repository's **Rules** tab, open **Customize**, then **Trusted CI
statuses** (after **Merge safety**), type the **Status name** your CI posts (such as `ci`) and the account
it is **Posted by**, then press **Add**. Mergepace looks the account up on
GitHub and keeps its ID, so a login someone else takes after a rename never
counts; a name that isn't an account is refused. It shows what gets looser first and
saves only when you press **Use it**. Only that status from that account
counts; every other status from a commit author is still ignored, and a
failing or pending status counts as usual. **Remove** takes a pair off at once.

Only the repository's admins can change the list. When a
workspace locks it, the fold shows the lock and the list, with no form. The same
list can be set in `.mergepace.yml` (`ci.trusted_statuses`, see the
[settings file](settings-file.md)) or with `PUT
/api/v1/levels/settings/ci.trusted_statuses?repo=` ([API](agent-tools-and-api.md)).

## Pull request checklist

The merge rules check also lists what a pull request seems to be missing,
from the files it changes:

- **Tests:** it changes code but no test file.
- **Docs:** it changes code but no docs file.
- **Change note:** it changes code but no change-note file. This line shows
  only once you name your change-note files (such as `CHANGELOG*`).

Each line says what to do next. It is a reminder only: it never holds a merge,
and the check's result and title are the same with or without it. Mergepace
works it out from the changed files it already read for the merge rules,
with no other request to GitHub.

When a pull request needs none, say so in its description on a line of its
own: `Tests: none`, `Docs: none` or `Change note: none`, followed by why
(`Tests: none, wording only`). That clears that line only; nothing else in
the description changes the checklist.

The defaults find code, tests and docs in most languages (Go, Python,
JavaScript, TypeScript, Ruby, Java and more), so most repositories set
nothing. To change which files count, or to turn a line or the whole
checklist off, see `pr_checklist` in the [settings file](settings-file.md#pr_checklist).
Workspaces can set it for their repositories and lock it.

You can also set it on the **Rules** tab: open **Customize › More**, then
**Pull request checklist**. Tick the lines you want, and open **Which files count** to edit
the four lists (code, test, docs and change-note files), one pattern per line.
What you leave as it is keeps following the level above, so a later change
there still reaches this repository. **Save** applies the change at once.
Turning a line off lists what gets looser and asks you to confirm first. If the
workspace holds the checklist, the page says so and nothing
changes here. **Use the inherited values** clears this repository's own
choices.

What a pull request seems to miss also appears under its row in **Needs you**
on Today when it waits for a person, once per item, with the next step. The
lines leave when the pull request is fixed or says why none is needed.

## Turn merging off

On the repository's **Rules** tab, under **Customize › Set for you**, switch off
**Mergepace merges** if you want to press merge yourself. Agents' pull
requests then wait for you, and they show up under **Needs you** on
Today. Switching it back on lists what gets looser first.

Each choice in the **Merge safety** section (trusted reviewer accounts, agent
checks, an approval counting after main is merged in, and how fast Mergepace
merges) saves as soon as you pick it, or when you leave a field you typed
in. The page then says **Saved:** with what changed and an **Undo**. A
choice that is looser (an approval that counts after main is merged in, or no
wait for a fresh base) lists the **Looser:** lines first and saves only when
you press **Use it**. The settings under **More** (label names, claims and
the instructions agents are told) save with the one **Save** at the bottom
of the page. Neither changes your rule lines: those change only in Customize.

Next: [How to add a second agent](../how-to/add-a-second-agent.md), or
[Troubleshooting](../troubleshooting.md) if a pull request won't merge.

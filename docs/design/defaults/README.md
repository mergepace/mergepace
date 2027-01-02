# What is on by default, and what the first setup offers (design, 2027-01-01)

Owner request (owner, 2027-01-01): features that save work and tokens should be on without anyone having to find them, in every repository, the ones already connected too. What needs a person's choice is offered during the first setup.

> This design wins over the launch, lean, app, recovery and resume designs for the default of the settings named here and for the first setup's last screen. Everything else in them stays. #1915; build tasks #1916 to #1921.

## Decided by the owner (2027-01-01)

- Four features are on by default, for new repositories and ones already connected.
- The planner, AI helper, fixing stuck work, security check, QA tester, docs writer, release notes and improver are offered during the first setup.
- These stay off: undoing a bad merge by itself, deleting leftover branches, a task for each random test failure.

Lines marked **(proposed)** are details the owner didn't name one by one.

## 1. On by default

| Setting | What it does | On when |
| --- | --- | --- |
| `branch_updates` | Merges main into an agent's pull request when only main moved | Agents may take tasks |
| `handoff.open_pull_request` | Opens the pull request for a branch a builder handed over | Agents may take tasks |
| `ci.rerun_failed_on_main`, `ci.rerun_stopped_on_pulls`, `ci.rerun_reported_flaky_on_pulls` | Runs failed or stopped tests once more | Agents may take tasks, and the code host already lets Mergepace write to CI |
| `save_work` | Saves a run's edits to a side branch as it goes | Agents may take tasks, and the repository is private |

- **"Agents may take tasks"** is the mode **Hand out work** or **Full**. In Watch only, and while the mode can't be read, none of them does anything.
- **Each keeps its limits.** Only agents' pull requests and branches Mergepace knows, each run or commit run again at most once, only a claim's files saved. Nothing counts as passed or approved because of them, and the merge rules don't change.
- **Nobody is asked for a permission because of this.** Without the code host's permission to write to CI, the three re-runs stay off, with no Setup row, message or question. Whether it is there comes from what the code host already says with each access token and from its "permissions accepted" event, never from a read of its own. Once it is granted, section 3 applies from then.
- **Private means known to be private.** A public repository keeps today's choice: Setup offers saving, and says that saved branches are public. When a private repository becomes public, no new claim gets a saved branch, unless a person had turned saving on; a run already working keeps the branch it was given. Its admins are told either way, and which saved branches exist, because those are public from that moment.
- **Saving needs the script.** Runs that `mergepace work` starts have it. For the others, Setup's Saved work step says only that the script is missing, with the button that opens its pull request. Mergepace never opens that pull request by itself.

## 2. What wins over a default

A default fills a gap. It never replaces an answer.

1. **On or off, chosen by a person** at the repository, its workspace or in the server's file: that choice, in today's order.
2. **`false` in a repository's own file** turns the default off. Today it reads as if the line were missing. It doesn't undo an "on" that a person picked on the page, so nothing that is on today goes off.
3. **A workspace or server that locks the setting, or allows only stricter,** without a value of its own: off, as it was when it was locked.
4. **Anything Mergepace can't read** (a value, a file, a lock, the mode, the visibility, the permission): off, until it can.
5. Otherwise, the default of section 1.

**An "off" that was never saved.** Some of today's forms save "off" as nothing, because it was the default. So:
- From now on "off" is always saved as "off", also where it equals the default.
- For a repository already connected, the saved list of changes ("What changed here", kept 400 days) decides: when its newest entry for that setting turned it off, it counts as off. When the list can't be read, the default waits.
- An "off" older than that list can't be told from "never chosen". Section 3 is the protection: nothing is written before the repository was told.

Each panel shows the value in force and where it comes from: "On: Mergepace's default", "Off: this repository's file", and so on. Any of them can be turned off there, with Undo.

## 3. Repositories that are already connected

**The one rule: a feature writes nothing in a repository before its people were shown it.** They are shown it by the screen where a person lets agents take tasks (the first setup, or the mode's own panel), or else by this notice. So a repository whose mode came from its workspace, the API or the server gets the notice too, new or not.

- **One notice per repository**, in Needs you, for the people who may change its settings. It goes away when answered, or by itself after 14 days **(proposed)**.
- **It starts nothing for 24 hours (proposed).** The time counts from when the notice was saved, so it works with nobody looking. Turned off within that time, a feature never ran.
- **One notice at a time.** A feature that arrives while the notice is open joins it, with its own 24 hours. The title says how many there are.
- It lists only what becomes on for that repository, each with its own **Turn off**, and one button, **Keep them on**, which starts them at once.
- What needs "Looser:" today keeps that line in the notice.
- A repository where nothing changes gets no notice. One in Watch only gets none while it stays there.
- Shown on a screen, there is no wait and no notice: a person just read the lines and pressed the button.
- Told is saved for each repository and setting, so a restart, a second server copy or a feature added later never tells anyone the same thing twice. If that can't be saved, the feature stays off.

The words:

> **Mergepace now does four more things by itself in acme/app**
> They start tomorrow at 9:15 AM. They save your agents' work and tokens. Turn off any you don't want.
> - Bring a pull request up to date with main · **Turn off**
> - Open the pull request when an agent can't · **Turn off**
> - Run failed or stopped tests once more · **Turn off**
> - Save work as it goes, on side branches · **Turn off**
>
> **Keep them on**

The three re-runs are one line with one switch here. Merging keeps its three rows.

## 4. The first setup's last screen

**"Turn on" gets one more part, "What else should your agents do?"** It is no fifth step. Leaving it as it is takes no extra press: the main button saves it with the mode, in one save.

| Row | Saves | Picked in advance | What the row says it costs |
| --- | --- | --- | --- |
| **Answer builders' questions** (planner) | `planner: questions` | Yes, when a connected agent can do it | A run only when a builder asks |
| **Explain what is stuck** (AI helper) | `recovery.helper` | Yes, where the server offers its own model; its checks are counted as today | Nothing from your agents |
| ↳ **Fix what is safe by itself** | `recovery.mode: fix` | No | Nothing, or one extra fixer |
| **Check security after merging** | `security: weekly` | No | One run a week |
| **Test the app like a person** | `qa` and `qa.url` | No | One run after each deploy, or one a day |
| **Keep the docs up to date** | `docs_tasks: on`, `docs.watch` | No | At most 10 small tasks a day |
| ↳ **Write release notes each week** | `release_notes: weekly` | No | One small task a week |
| **Suggest improvements** (improver) | `improver: daily` | No | At most one run a day |

- **The rule for picking in advance:** it runs only when something already waits for it, and it never changes code. A new row follows the same rule.
- **The AI helper** is that server's default already, so its tick shows what is in force, and taking it off picks rules only. On a server with no model of its own it isn't ticked, and a connected agent can do it.
- **The QA tester and the improver open issues** in the repository. Their rows say so.
- **Nothing is asked that Mergepace can find out.** The QA tester's address is filled in from the newest deploy, and it runs after deploys where there are any, else daily. Without one, the row asks for it when ticked. The address always shows, with "It clicks and types there like a person. Use a test address if this one holds real data." The docs writer's folders are filled in with the ones that hold most of the code, and can be changed.
- **Who does it:** the agent connected in step 2, with one save, as each panel's own "Turn on" does. A row no connected agent can do isn't ticked and says what it needs. The issue sorter is never offered here: it reads strangers' text, so it needs an agent of its own that can only read.
- **"Looser:"** stands under each ticked row that has one. They join the one ask that "Turn on" already has, so there is no second one.
- **One save, all or nothing.** When one part can't be saved, nothing is, and the screen says which part and why, with the ticks kept. A row locked from above can't be ticked and says who locked it.
- **The features of section 1** are one line above the button: "Mergepace also brings pull requests up to date, opens them when an agent can't, runs failed tests once more and saves work as it goes." It names only the ones that will be on, and **Change** opens their switches.
- **The daily limit on agent starts holds** for all of this.
- **Not now** (stay in Watch only) turns on none of it. The ticks are not kept.
- **Agents that already open pull requests** (no tasks given out): only the AI helper's two rows are shown.

**Afterwards, in a repository already connected:** Setup has the same list as one optional step, "What else can your agents do?". It isn't counted as left, nothing in it is ticked in advance, and **Not now** puts it away for good. What is on already isn't listed. Each feature is turned off in its own panel.

## 5. What changes in the other designs

- **AGENTS.md, "Read-only by default":** the four features of section 1 become exceptions, with their conditions. That file changes in a task of its own, because a person allows it first. No build task starts before both are merged.
- **Resume, section 1:** saving is on by default in a private repository.
- **Launch, "Flaky tests don't stop the team":** the re-runs are on by default where the permission is already there.
- **Recovery:** the modes and their defaults stay. The first setup shows them.
- **Lean:** "Moving a setting changes no value" was about that move. This design does change defaults, and says so to each repository.
- **App, "First run":** the last screen gets the part of section 4.

## 6. Did it help?

Counted from saved events, per repository and week: pull requests Mergepace updated or opened, runs of tests that passed the second time, runs continued from saved work, and how often each feature was turned off. Each build step saves its own event. Showing them in the Report is not in these tasks.

**Look again after 30 days:** a feature that more than 1 in 5 told repositories turned off goes back to being offered **(proposed)**.

## Build order

1. #1916: the list of new defaults, who was told, the notice, and `branch_updates`.
2. #1917: `handoff.open_pull_request`.
3. #1918: the three re-runs.
4. #1919: `save_work`.
5. #1920: which extra jobs fit, and the one save.
6. #1921: the part on "Turn on", and Setup's optional step.

Every step fails closed: with the notice, a lock, the permission or the visibility unread, nothing is written.

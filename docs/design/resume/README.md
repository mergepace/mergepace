# No work lost: save, stop, resume (design, 2026-12-26)

Owner request (owner, 2026-12-26): when agents run out of credits, or stop for any other reason, nothing is lost and the work goes on by itself.

> This design adds to the [launch](../launch/README.md), [usage](../usage/README.md) and [recovery](../recovery/README.md) designs. It wins over them for what happens to a run that stopped, its task and its launcher.

**The promise:** at most about 5 minutes of edits are lost, the next run continues instead of starting over, and agents work again within about 10 minutes of the credits coming back. Nobody presses anything.

**Not promised:** edits made after the last save when a machine is killed, and what a cloud run was thinking. Its work and a short note are kept.

## Approach (owner, 2026-12-26)

- **Picked:** the work is saved outside the run, and any agent can continue it. Git holds the edits, Mergepace holds the state. It works for every kind of stop, every agent tool and every git host.
- **Not alone:** restarting faster. It loses half-done work.
- **Not alone:** resuming the same session. It depends on one tool, and a cloud run's session can't be resumed by Mergepace. It stays a shortcut on a worker's own machine (section 4).

## Built first

- #1453: the branch a stopped run pushed is saved, wherever it ran.
- #1454: builders push as they go, and continue a branch an earlier run left.
- #1455: a stopped connection is tested every hour.

## 1. Save as it goes

- A run's edits are saved every 5 minutes when something changed, and when the run is stopped. It costs no tokens: a script does it, not the agent.
- The script belongs to the agent's adapter (a hook, where the tool has them), and runs as a process of its own, so it finishes when the tool has ended. `mergepace work` does it for tools that have none.
- It makes its commit from an index of its own, so the agent's staging, branch and history are never touched. It pushes to one **saved branch** per claim, which Mergepace names.
- **What is saved:** only files the claim covers. Never an ignored file, and never one that looks like it holds a secret (the check behind the "no secrets" rule). Files left out are named in the note, so nothing is dropped in silence.
- Public repositories too (owner, 2026-12-26): the saved branch is then public, like any branch.
- A saved branch gets no pull request, and never counts as work handed in. Mergepace deletes it when the task's pull request merges or its issue closes, and after 7 days at the latest.
- It writes to the repository, so it is a setting. In a private repository it is on by default, after the repository was told (owner, 2027-01-01; [defaults](../defaults/README.md)). In a public one it is off until an admin turns it on, and Setup offers it as one step.

## 2. Say why it stopped

- A cloud run often can't reach Mergepace from a script, but it can push. The last save's commit message carries fixed lines: the start ID, why it stopped (`credits`, `time_limit`, `error`) and when the credits reset, if known.
- The git host's push event brings it to Mergepace: an event, no polling. A run that can reach Mergepace sends the same facts with `report_usage` (`end: plan_limit`, which then takes `resets_at`).
- Mergepace reads the lines only on the saved branch it named, pushed by the account the run called in as. They can only make starts wait. A reset time more than 24 hours away is tried again each day.
- No word at all (the machine was killed): the silence rules decide, and the last save is used.

## 3. Interrupted, not failed

- The claim ends at once. The task's files stay held for its continuation, and the task goes first among the tasks of its label.
- It doesn't count as given back, never sets the task aside, and never marks a launcher as stopped.
- A task interrupted 3 times in a row with nothing new saved is set aside for a person.
- A review that was interrupted is handed out again at once. Findings already posted stay.
- Today shows one line for all of them, for example "Out of credits. The work on 4 tasks is saved. Agents start again about 15:45." It isn't under Needs you: nobody has to act.

## 4. Continue

- The next run's answer has a **resume note**, made from facts: the saved branch, the files changed, the checks that passed or failed and on which commit, the review findings still open, and the files the save left out. The last run's own line about what is left comes with it, marked as outside text.
- It starts from the saved branch, reads the difference and goes on.
- **On a worker's own machine** the folder is kept, and the same session is resumed after the reset when the tool can. If that fails, the resume note is used.
- **If the stopped run wakes up later,** its first call says the task went on without it (`stop`, `taken_over`). It can only push to its own saved branch, so two runs never overwrite each other.

## 5. Start again

- Credits belong to an account at one AI provider, not to the login a run signs in to Mergepace with (owner, 2027-01-01). One person often connects agents of several providers with one login, and one provider running out says nothing about the others.
- One stop holds every connection that uses that provider's account, and one run of that account that calls in frees them all. Connections of the same vendor and login count as one account.
- An agent that can run several providers' models says which provider refused. When Mergepace can't tell the provider, it holds only the connection whose run stopped.
- Mergepace never sees or saves a provider's key, also not to tell two accounts apart.
- At the reset time one interrupted task starts. When its run calls in, the others follow over a few minutes, never all at once.
- With no reset time known: after 30 minutes, then every hour.
- **Another connected account, or another agent tool, takes the interrupted tasks over meanwhile, by itself** (owner, 2026-12-26). The usual limits, tiers and roles hold. Mergepace never turns on paid extra usage.

## 6. Slow down before the limit

- From 80% of a plan window: no new big task. From 90%: no new task, so what is left goes to finishing, reviewing and merging. From the plan limit already set (95%): nothing starts.
- The percentage is what runs report. Without it, Mergepace uses what earlier stops taught: the tokens reported in the window before each one. With neither, this step does nothing.

## 7. Prove it

- A simulator test stops a run at each step (nothing edited, edited, committed, pushed, pull request open, reviewing) and fails when saved work isn't continued.
- The Report shows: tasks interrupted, how many were continued, minutes of work lost (from the last save to the last sign of the run), and the time from the reset to the first run that called in.

## Build order

1. Sections 3 and 5: the interrupted state, one hold per account, the restart.
2. Sections 1 and 2: the saving script and the stop's reason. Then the resume note (4).
3. The takeover (5), and the same session on a worker's machine (4).
4. Sections 6 and 7. The simulator test starts with step 1 and grows with each.

## Tried (2026-12-26)

One agent tool, run in a cloud session, against a stand-in for its AI service that refused the second request as out of credits. A file was half-written and nothing was committed.

| Question | Result |
|---|---|
| Is a stopped run told? | Yes. Its "turn failed" hook ran, with the reason `rate_limit` and no reset time |
| Can the hook save the work? | Only from a process of its own. Without a person at the terminal the tool exits without waiting for the hook, and the save was cut off (2 of 2). Started as a separate process, it arrived (2 of 2), about 2 seconds later |
| May a cloud run push the saved branch? | Yes, under a name like `mergepace/saved/…` |
| Is the agent's own work untouched? | Yes: its branch and staging were as before |

So the save every 5 minutes is what the promise rests on, and the save at the stop is a bonus: a machine that is gone within 2 seconds sends nothing.

## Still to try

- What a launcher's platform answers to a start when the account is out of credits. It can only be seen when that happens: save the answer's status and reason with each such start.
- Whether a cloud run started by a launcher keeps its machine for those 2 seconds, and whether the platform continues it by itself later.
- Whether a cloud run may delete the saved branch. If not, Mergepace deletes it as its App.

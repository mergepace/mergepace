# Changes and undo in detail

Every detail. For the short version, read [How to see and undo a change](../how-to/see-and-undo-a-change.md).

**Recent changes** on Rules lists the last 5 changes saved at your repository: who made each one, what changed, the value before and after, and when. It answers "who changed that, and what was it before?", and **Restore** puts the earlier value back. **Today** shows the changes made since you last opened it: see [Since you were last here](#since-you-were-last-here).

1. On the repository, open **Rules**.
2. Open **Customize: per-folder rules, required checks, security, loaded rules** at the bottom and scroll to **Recent changes**, just above **More**.

Each line reads "who · what: before → after · when". For example: `alice · Agents at the same time: 1 to 3 → 2 to 4 · Fri Nov 20, 09:30` (shown in your time zone). When the two ends are the same, it is one number: `3 → 3 to 6`.

- **Mergepace** as the person means Mergepace made the change itself, for example when it pauses merging.
- Limits you change on **Team** (how many agents, how much they may use) show here too.
- A change to the merge rules or to a long text, such as what agents are told with each task, says **changed** instead of the whole value.
- **No changes yet.** means nothing was saved at this repository. Changes saved before Mergepace kept this history aren't listed.
- If the list can't be read, the rest of the page still works. Try again in a minute.

Anyone who can open Rules sees the list.

## Put a value back

The newest change of each setting has **Restore** (**Restore the earlier rules** for who may merge). Press it to put back the value from before that change.

- If that is the same or stricter, it saves at once and the page says what it saved, for example "Saved: Merges per hour: 3 → 2", with **Undo**.
- If anything gets looser, nothing is saved yet: the page lists the "Looser:" lines, in the same words as saving that value yourself would show, for example "Looser: merges per hour was 2 an hour (from this repository), now 5 an hour (from organization acme)." **Use it** saves; **Keep** leaves things as they are. The saved change keeps the same lines in its history.
- If Mergepace can't read or compare the values just now, it counts the change as looser and asks the same way.
- If the setting changed since you opened the page, nothing is saved: the page says so and shows the list as it is now. Press **Restore** again if you still want to.

The restore is a change like any other: it shows at the top of Recent changes and in **What happened**, so it can be restored in turn.

Only the repository's admins see **Restore**, and Mergepace checks that again when you press it. An older change of a setting that changed again has no **Restore**: putting it back would quietly undo the later change too. A change whose earlier value a lock from above (or an "only stricter" level) wouldn't allow has no **Restore** either. Rules that hold this repository's own file rules can't be restored here either: change them in **Customize your rules**.

## Since you were last here

When you're signed in, **Today** lists, under **Needs you**, the changes saved at your repository since you last opened Today: who made each one, the value before and after, and when, newest first. The heading says when you were last here, in your time zone.

- The section opens with a line like "3 pull requests merged · 1 stuck · **See them**" (the **See them** link opens the report). It's shown only when something merged since your last visit or something is stuck now.
- It lists at most 10. If there are more, **And N more on Rules › Recent changes** takes you to the full list, with Recent changes already unfolded.
- Your own changes are listed too, so you can see everything that changed.
- Nothing changed since your last visit, or it's your first visit? The section isn't shown.
- Reloading Today, or coming back within half an hour, keeps the same list. After that, your next visit starts from this one.
- Mergepace keeps when you last opened Today for each repository, so it's the same after a restart and on every server. See [What Mergepace keeps](../what-mergepace-keeps.md).

The newest change of each setting has **Undo** (**Restore the earlier rules** for who may merge), for admins. It works exactly like **Restore** above and takes you to **Rules**: if the change back makes anything looser, nothing is saved until you see the "Looser:" lines and press **Use it**.

## See why Mergepace did something to a pull request or a task

Every task and its pull request have one **task page**. Open it from the task's card on **Work**, from **Why** on a **Needs you** item or a notification, or at `/r/<owner>/<name>/task/<task>` or `/r/<owner>/<name>/pr/<number>` (both open the same page once Mergepace has seen the pull request opened for the task), for example `/r/acme/app/pr/7`. It shows, from top to bottom:

- the title, its state (**Needs you**, **Waiting**, **Moving**, **Up next**, **Merged** or **Closed**: a task that is free again or worked on by another agent shows where it is now, with one line that its pull request was closed without merging) and **Follow**, which sends you a notification on each change to its pull request, in your Notifications (the page says so beside the button; **Following ✓** stops it);
- the steps it goes through, the columns of **Work** (Up next → Working → Pull request → Review → Merging → Merged), with when each was reached and how long the current one has taken;
- the one thing it needs from you, if any: the agent's question with one button per option and **Write my own answer**, **Allow**, **Hand out again**, or, once merged, **Undo this merge**, which asks "Undo #N?" on the same page with **Undo this merge** and **Cancel** (see [How to undo a merge](../how-to/undo-a-merge.md)). Each button does what it does on Today, with the same checks, and brings you back to the page;
- **What happened**: what Mergepace decided about it, oldest first, each step with the reason in plain words and its time on your own clock; with a long history the newest steps show and the earlier ones are folded. A claim given back after its pull request opened reads "Handed in", one merge is one line, and the same "Allowed to merge" answer for one commit shows once with its first and last time;
- **For engineers**, folded: the task and pull request numbers, its files and the folder its agent holds, the checks, the link to GitHub, and the raw log with exact times.

- A task or pull request number Mergepace has nothing about gives a "not found" page, with no **Follow**.
- Anyone who can open the repository's **Today** page can open it. Everyone else gets the same answer as for Today.
- The page opens at once from what Mergepace saved. When it has nothing about where the task is yet, it says "Reading…" and fills in by itself.
- The same answer seen again and again (a merge check that said "not yet" ten times) shows as one step with its first and last time in the raw log.
- It shows the newest 500 steps from the last 400 days. A task or pull request with nothing saved says so.
- A task held because someone without write access edited it after it was labelled shows who edited it and its text as it is now, marked as outside text. If you have write access and are signed in, read it and press **Accept**: Mergepace hands the task out again, and its page says who accepted it and when (the accept is also listed in **Changes and actions** below). Everyone else sees who can accept it. See [When a task is edited after it was labelled](../../tasks.md#when-a-task-is-edited-after-it-was-labelled).

## Changes older than the last five

**Report › For engineers › Everything that happened**, filtered to **Changes and actions**, lists every change and action from the last 400 days, newest first, 50 at a time: press **Show older** for the next 50. It doesn't depend on the period you picked above it. If you may change the rules, a setting change there ends with **Change back**, which opens Rules › Recent changes. If Mergepace can't read the older ones, the list says so; try again in a minute.

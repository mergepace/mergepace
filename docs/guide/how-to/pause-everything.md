# How to pause everything

**Pause** stops Mergepace, at once, in one repository:

- nothing merges: Mergepace merges nothing, and `can_merge` answers "no"
  to every agent;
- no agent is started;
- no work is handed out: `next_task` and `claim_task` answer `wait` with
  the reason `paused`, so running agents stop at their next step. Their
  claims are kept;
- the fix for main is held too, unless a person merges it.

Pull requests a person merges by hand on the code host aren't stopped:
Mergepace's check keeps reporting as before, so nobody is locked out.

## Pause all repositories at once

On **All repositories** (Home), press **Pause all**. The page names the
repositories it pauses: the ones you may pause. Any others are named as left
out. Pick the end, as for one repository, and press **Pause all**.

- Each repository is paused as if you had done it there, with its own line
  in **What happened**.
- A repository that is paused already keeps its own end.
- Afterwards the page says how many were paused, which needed nothing, and
  which couldn't be paused and why.

**Resume all** shows on the same page while your last **Pause all** is on. It
ends only the pauses that press made, in the repositories you may resume
(admins). A repository someone else paused, or you paused on its own, stays
paused.

While a repository is paused, its **Today** headline says "Paused until …
Nothing starts and nothing merges." with **Resume**.

## Pause

On the repository's **Today** page, press **Pause** under the answer at the
top. In the panel that opens, pick when it ends under **Until** and press
**Pause**:

- **Until I resume** (the default): it lasts until an admin presses
  **Resume**;
- **For an hour**, **Until this morning** (before 9:00) or **Until tomorrow
  morning** (after), and **Until 22:00 today** while that is ahead, on your
  own clock. Each says the day and time it means, also on the nights the
  clocks change. **Until 22:00 today** is when the pause ends, not when it
  starts;
- **Until a day I pick**: the date and time you pick, at most 90 days ahead.

The button says what will happen, for example **Pause until Sat 9:00**.

If somebody already paused, it asks first: "Already paused until … by …. End
it at … instead?" Nothing changes until you say yes. A tab that was open
before the pause ended saves nothing: "Nothing was changed: the pause already
ended. Pause again?"

A pause with an end resumes by itself then, and **What happened** on Today
says so.

While a pause has no end, Mergepace doesn't open or reopen the status
issue ("Mergepace: waiting for you"): a closed one stays closed until
someone resumes. An open one is still kept up to date, and closed when
nothing waits. A pause with an end doesn't change the status issue.

If Mergepace can't read the repository's ID from the code host when you
pause (everything holds then anyway), the pause is still saved, on the
settings saved under the repository's name. If the repository turns out
to have been deleted and replaced by a new one with the same name, that
pause belongs to the old repository and doesn't carry over to the new
one: pause again once Mergepace can read the ID.

Anyone with write access to the repository can pause. While it lasts,
Today shows a card with who paused, when it ends, and how many pull
requests and tasks wait. The other tabs show "Paused by <person> since
<time>, until <time>. Nothing merges or starts." On **Work**, ready tasks say
**Waits while paused**.

**Needs you** has one line for the whole pause, such as "Resume: 14 changes
wait", with **Resume** for an admin. It counts as one on the bell, on Home, in
the repository menu and in the digest. A pull request that waits for something
else too, such as changes someone asked for, keeps its own line. The menu and
Home say **Paused** for the repository, unless tests fail on main: that comes
first.

## Resume, or change when it ends

Only the repository's admins can resume or change when a pause ends: they
see **Resume** and **Change when it ends** on Today's paused card. **Resume**
says what starts again (merging and starting agents, and how many pull
requests could merge and tasks are ready) and resumes. Keys never can. **Change when it ends** starts at the end that is set.
The rest of the page follows at once, without loading it again.

Each pause, change and resume is in **What happened** on Today and in the
Report's **Changes and actions**, with who did it.

## From an agent or a script

With the connector, the `pause_everything` tool pauses (it never resumes).
It always needs `repo`: it never picks the repository you used last.
With the API, any key that works on the repository can pause:

```sh
curl -X POST https://mergepace.example.com/api/v1/pause \
  -H "Authorization: Bearer $MERGEPACE_API_TOKEN" \
  -d '{"repo":"owner/name","until":"2026-11-09T09:00:00Z"}'
```

Leave out `until` to pause until someone resumes.

A pause made with an agent's key (the key Mergepace gives each run it
starts) always ends by itself within an hour: without `until`, or with a
later one, it ends an hour from now; an earlier `until` is kept. The pause
still starts at once, and the answer says when it ends ("Paused until
09:00 UTC: pauses made by an agent's key end by themselves within an
hour."). An agent's key never changes a pause already in force. This way
an agent that goes wrong can stop work, but can't hold the repository
until someone notices. Your own access keys and the server's own key
pause until someone resumes, as above.

The answer has `paused`
and `held`: `held` is true whenever nothing merges, starts or is handed
out, also while Mergepace can't read whether the repository is paused (for
example while it can't read the repository's ID); `text` says why.
`POST /api/v1/resume`
with `{"repo":"owner/name"}` works only with the server-wide access key
(whoever runs the server); other keys get "Only a person can resume, not an access key. An admin presses Resume on the repository's Today page."

## Pausing only starts

To stop only new agent starts and leave merging and hand-outs as they are,
pause starts instead: `POST /api/v1/launchers/pause-all` (see
[the launchers reference](../../launchers/README.md#pause-and-resume-all-starts)), or
pause one launcher.

While starts are paused, **Pause new starts only** says **Yes** (**Agents › Agents at once**, under
**Changed less often**). An admin picks **No** there to turn starts back on (or calls
`POST /api/v1/launchers/resume-all`). The menu and Home say **Starts paused**,
and **Needs you** has one line for the changes that wait for a reviewer, with
**Resume starts** for an admin.

Things a pause does not stop:

- A scheduled task you made yourself on a platform still wakes up and
  uses your plan. Pause it on that platform too.
- A workspace-wide pause isn't there yet: pause each repository.

To stop only one agent, see [How to pause one agent](pause-one-agent.md).

Next: [How to read the Report](read-the-report.md).

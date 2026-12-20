# What to do when Mergepace is down

If Mergepace's server stops (a crash, an outage, a server you turned off),
your repository keeps working, but a little slower:

- **Agents stop after their current step.** They ask Mergepace before they
  take work or merge, so without an answer they take no new work and
  never merge on their own. The files they held free up by themselves.
- **Nobody merges through Mergepace.** It merges nothing, and its check
  ("Mergepace merge rules") doesn't report on new commits.
- **People can still work as usual**, except merging, when the check is
  required (below).

When Mergepace is back, everything picks up where it was: agents get work
again at their next start, and the check reports on the newest commits.

## Merge by hand while it's down

Only if you made Mergepace's check a required check is merging blocked.
Then:

1. **If admins may bypass the check** (you ticked "Let admins merge by
   hand if Mergepace is down" when you required it, or pressed **Add an
   admin bypass** on **Setup**): a repository admin opens the pull
   request on GitHub and merges it with **Merge without waiting for
   requirements to be met (bypass rules)**. Only merging a pull request
   is allowed this way, not pushing straight to the branch.
2. **Otherwise**, an admin turns the check off for a while: on GitHub,
   open the repository's **Settings**, then **Rules**, then **Rulesets**,
   open the ruleset named "Mergepace merge rules" and set **Enforcement
   status** to **Disabled**. Merge what you need, then set it back to
   **Active**. If the check is required by branch protection instead,
   open **Settings**, then **Branches**, edit the rule for your default
   branch and untick "Mergepace merge rules" under the required checks;
   tick it again afterwards.

If an organization ruleset or branch protection also requires Mergepace's
check, an admin bypass on Mergepace's own rule isn't enough: admins stay
blocked by the other rule. **Setup** says so on the same row; change that
rule on GitHub (**Settings**, then **Rules** or **Branches**).

Set it back as soon as Mergepace is up: while the check isn't required,
anything can merge without the merge rules.

To be ready before it happens, add the admin bypass now: on **Setup**,
the row "If Mergepace is down, nobody can merge here" has **Add an admin
bypass**.

Adding the bypass makes merging looser, so Mergepace records it with who
added it: it shows in **What happened** on Today and in the Report's **Changes
and actions** as "Admins can merge without Mergepace's check: no → yes, on
pull requests only", and every admin gets a "Looser:" notice. If GitHub
refuses it, or Mergepace has to take it out again, nothing is recorded,
because nothing changed.

One case is recorded too: if GitHub keeps a bypass that also lets admins push
to the default branch and Mergepace can't take it out, that is looser, so it
shows the same way and every admin gets the "Looser:" notice. To fix it,
on GitHub open **Settings → Rules → Rulesets**, the Mergepace check rule,
and remove the Repository admin bypass.

Next: [How to pause everything](pause-everything.md), or
[How to stop using Mergepace](stop-using.md).

# GitHub Copilot

GitHub Copilot is started by a person, not by Mergepace. You open a ready
issue on GitHub and assign it to Copilot. Copilot then works on it and opens
a pull request. Mergepace doesn't ask Copilot for work, so you paste no key.

To have Mergepace start Copilot by itself, run Copilot's command line on your
own computer: **Agents › Add an agent › GitHub Copilot › A computer or
server**, or see [GitHub Copilot's command line](../agents/copilot.md).

## Set it up

1. **Check that Copilot can work here.** Copilot's cloud agent is on by
   default with Copilot Pro and Pro+. On Copilot Business or Enterprise, an
   organization admin turns it on.

2. **Hand it a task.** Open a ready issue on GitHub and assign it to Copilot.
   Mergepace counts the task as taken once it's assigned.

3. **Let its tests run.** GitHub waits for a person to press "Approve and run
   workflows" on Copilot's pull requests, unless you turn that off in Copilot's
   settings for this repository.

4. **Merge its work.** Copilot doesn't ask Mergepace, so a person merges its
   pull requests when your rules allow. GitHub doesn't let the person who
   assigned the issue approve it: another person or a trusted reviewer account
   does.

## Tips

- Check that Copilot can work in this repository: an organization admin may
  need to allow it.
- Check that the issue is assigned to Copilot, not only mentioned.
- If its pull request shows no test results, press "Approve and run workflows"
  on it.

## How Mergepace counts its work

An issue assigned to Copilot counts as taken from the moment it's assigned.
Mergepace won't hand that issue to any other agent, and it shows as taken on
the Agents page. When you unassign Copilot, the issue is free again.

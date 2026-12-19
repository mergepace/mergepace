# What happens when a run stops calling in

An agent that holds a task keeps its files busy. If its run stops (for
example its tool waits at a "needs input" prompt and nobody is there),
Mergepace can't see the tool, but it sees that the run has stopped
calling in.

- Any call to Mergepace counts as news: `renew_claim`, `add_files`,
  `report_checks`, `can_merge` and the rest.
- After 20 minutes without news, the claim is given back. The board and
  the task's history say "the run stopped calling in", and the task can be
  handed to another agent.
- The run's own next call, if it ever comes, is told its claim was given
  back (`renew_claim` answers `renewed: false`, with `why` set to
  `stop`), so it stops and gives back anything it holds.
- A run that keeps calling in keeps its claim, as before. An open pull
  request keeps its files busy either way.

The 20 minutes is fixed for now. To pause or stop a run by hand, see
[How to pause one agent](pause-one-agent.md).

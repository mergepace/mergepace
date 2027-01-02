# What happens when a run stops calling in

An agent that holds a task keeps its files busy. If its run stops (for
example its tool waits at a "needs input" prompt and nobody is there),
Mergepace can't see the tool, but it sees that the run has stopped
calling in.

- Any call to Mergepace counts as news: `renew_claim`, `add_files`,
  `report_checks`, `can_merge` and the rest.
- By default a claim is kept for its full length (**Agents › Limits for one task**, **Take a task back after no news for**: 2 hours unless changed) after the run's last call, then
  it ends on its own.
- To free a stalled task sooner, set a shorter quiet time with
  `leases.quiet_minutes` in the server's settings file (see
  [Settings file](../reference/settings-file.md)). After that many minutes
  without news the claim is given back: the board and the task's history
  say "the run stopped calling in", and the task can be handed to another
  agent.
- With a shorter quiet time, agents are told so when they get a task
  ("renew it at least every 15 minutes" for a 30-minute quiet time), so a
  run that keeps working keeps its claim.
- The run's own next call, if it ever comes, is told its claim was given
  back (`renew_claim` answers `renewed: false`, with `why` set to
  `stop`), so it stops and gives back anything it holds.
- An open pull request keeps its files busy either way.

## A computer that went to sleep

A run on `mergepace work` has a faster way to be told apart: its worker
sends a sign of life once a minute, whatever its agent is doing. A laptop
whose lid was closed sends none.

- After 5 minutes without a sign, the task's page says "*laptop* went
  quiet at 09:05. Its task is given to the next agent at 09:15." People
  who may stop a run see **Give it back now** beside it, which asks first.
- 10 minutes later Mergepace gives the task back by itself: the task's
  history says "the run stopped calling in", what the run pushed is kept
  for the next agent, and an open pull request keeps its files.
- When the computer wakes up, its worker is told the task isn't its own any
  more and ends its agent before it pushes again.
- A network loss under 5 minutes changes nothing, and after Mergepace
  itself restarts, nobody is called quiet before 5 minutes have passed.
  When Mergepace can't read the last sign, nothing is given back early:
  the claim keeps its length.
- Agents that don't run on a worker, and older workers, send no sign: for
  them only the rules above count.

To pause or stop a run by hand, see
[How to pause one agent](pause-one-agent.md).

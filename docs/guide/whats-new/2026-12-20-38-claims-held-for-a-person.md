---
week: 2026-12-14
kind: Mergepace now
---
- **Agents can't claim agent rules, `.mergepace.yml` or CI on their own.** With Agents decide, Mergepace already held tasks that could change those files until a person allows them on Today. Now an agent's own claim is held too: a claim naming such files, under any task or none, is refused unless they sit inside the `Paths:` line of the task it claims, and a person allowed that task (or it never needed it). The refusal tells the agent what a person must allow. With Ask a person, nothing changes. See "Tasks held for a person" in [the planner agent](../../tasks.md#the-planner-agent).

---
week: 2026-12-28
kind: You can now
---
- **Run more than one agent in your CI.** Open **Agents › Add an agent › In my CI** again to add another agent, or the same agent with another model or provider: Mergepace names its file for you (`mergepace-launcher-2.yml`, then `-3` and so on) and leaves the first file and its connection as they are. Each request waits for its own file to be merged, with the same checks as before, and each connection on **Agents** names the file it runs. **Stop using Mergepace** removes them all. Nothing changes for an agent you already run with `mergepace-launcher.yml`.

---
week: 2026-12-21
kind: Mergepace now
---
- **Workers put your skills in place for the agent.** When `mergepace work` starts an agent, it writes the skills for that role into the checkout's skills folder (`.claude/skills` for Claude Code, `.agents/skills` for other agents), keeps them out of git, and removes them when the run ends. A skill folder with the same name already in your repository is left alone and used as it is; the start line says so. A skill that can't be fetched is named on the start line and the run goes on without it.

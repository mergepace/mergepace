---
week: 2026-12-14
kind: You can now
---
- **Add skills to the server's settings file.** In the server's `agent_references`, a reference with `kind: skill` (and its `name`, `when` and `roles`) is a skill: a folder with `SKILL.md` at its top, from your organization or any public repository. Mergepace checks each skill and reads it, but doesn't send skills to agents yet: a later change does that. A skill from a public repository never moves on its own: each new version is held for a person to check, and one that turns private or is deleted stops being read. See the [settings file reference](../reference/settings-file.md#agent_references).

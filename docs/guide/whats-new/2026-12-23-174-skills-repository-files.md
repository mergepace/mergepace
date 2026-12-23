---
week: 2026-12-21
kind: Mergepace now
---
- **Repository files can check for skills.** A new "skills" kind in the repository files list is present when `.agents/skills/` holds at least one skill folder with a `SKILL.md`. If skills sit only in an agent tool's own folder, Mergepace says so ("Skills only in .claude/skills/: other agent tools won't see them."), and it says "Can't find <skill> in <repo>" for a skill in force whose folder is missing from the repository. It is off until you set it to recommended or required (`repo_files: {skills: recommended}`); when required, the task Mergepace files only adds the folder with a one-line README and never writes a skill.

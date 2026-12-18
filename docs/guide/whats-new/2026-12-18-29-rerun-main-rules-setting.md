---
week: 2026-12-14
kind: You can now
---
- **Turn on "Run main's failed jobs again once" on the Rules page.** You no longer have to edit `.mergepace.yml`: tick it on a repository's Rules page, or set it once for a project or an organization (Rules › CI) and every repository below follows. Turning it on lists a "Looser:" line first, because it starts runs in your repository's tests. A project or organization can lock it off. A repository's own `.mergepace.yml` with `ci.rerun_failed_on_main: true` still turns it on. If GitHub hasn't given Mergepace the Actions: Read and write permission, the Rules page says the setting waits for it and points to Setup, where you can grant it.

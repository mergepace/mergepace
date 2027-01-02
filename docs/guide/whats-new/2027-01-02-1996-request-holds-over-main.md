---
week: 2026-12-28
kind: Mergepace now
---
- **Keeps a request for changes after main is merged in.** Merging main into a pull request, with **Update branch** or by Mergepace itself, no longer lifts a reviewer's request for changes when the pull request's own changes stay the same. The request holds until a commit changes something of the pull request's own or the reviewer approves, and the builder is still started to fix it. Mergepace also no longer brings such a pull request up to date itself.

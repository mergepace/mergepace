---
week: 2026-12-21
kind: Mergepace now
---
- **A new repository keeps an approval when only main is merged in.** A repository the app is installed on from now on starts with "An approval counts after main is merged in" on, so a reviewer agent doesn't read a pull request again when nothing in the change is different. Turn it off in Rules › Customize › Merge safety. Repositories already connected keep what they have, and a workspace, project or server that locks it off still wins.

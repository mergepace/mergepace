---
week: 2026-12-14
kind: Mergepace now
---
- **A builder started to fix requested changes now gets the request, also when a reviewer agent asked by comment.** Before, only a code host review reached it, so a builder fixing a "Review on <commit>: Request changes" comment was told the review couldn't be read and, with git-only access, gave the task back. Two of those in a row left the pull request waiting for a person.

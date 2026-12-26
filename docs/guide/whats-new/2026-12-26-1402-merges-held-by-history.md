---
week: 2026-12-21
kind: Mergepace now
---
- **Merges in busy repositories are no longer held by a slow read.** Mergepace saved the same "a fixer was started" and "the fixer stopped" lines in a repository's history again and again. The history grew until the read before each merge ran out of time, so approved pull requests waited with "couldn't check just now what its other copies merged lately". Each line is saved once now, and that read takes the same short time however long the history is.

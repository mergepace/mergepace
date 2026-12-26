---
week: 2026-12-21
kind: Mergepace now
---
- **One order decides which pull request merges first, and nobody loses their place.** Merge trains, bringing branches up to date one at a time, the checks after merging starts again, and reviewer starts all use the same order: the fix for a failing main, then security fixes (the task has the `security` label), then pull requests that waited past the merge wait, then the one that unblocks the most tasks (whole `After:` chains counted), then the one waiting longest. How long a pull request has waited is saved, so a train that ends, a new push, a restart or a check more than 30 minutes later no longer sends it to the back. Changes asked on it, or its own tests failing, start the wait again. The train's line says who goes first and why ("#12 goes first: security fix.").

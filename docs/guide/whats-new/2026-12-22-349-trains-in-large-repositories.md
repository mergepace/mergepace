---
week: 2026-12-21
kind: Mergepace now
---
- **Merge trains run in large repositories, and keep running after each merge.** In a repository with more than 5,000 files and folders, Mergepace never learned whether your CI runs on train branches, so ready pull requests always merged one by one. It now finds your CI files whatever the repository's size. It also keeps what it learned when a push changes no CI file, instead of waiting for the next Setup check after every merge. See [What a train needs](../../merge-queue.md#what-a-train-needs).

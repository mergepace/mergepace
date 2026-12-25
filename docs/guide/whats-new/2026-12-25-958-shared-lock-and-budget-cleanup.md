---
week: 2026-12-21
kind: Mergepace now
---
- **Removing a repository's last shared launcher now removes the lock that came with it.** The repository's own launchers serve it again, instead of staying blocked by a lock on launchers it no longer has.
- **Deleting an organization's data now also deletes the spending counts of shared budgets whose repositories are all its own.** A shared budget that also holds another organization's repository keeps its counts.

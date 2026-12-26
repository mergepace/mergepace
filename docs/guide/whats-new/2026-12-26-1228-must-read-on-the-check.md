---
week: 2026-12-21
kind: Mergepace now
---
- **The merge check shows which must-read texts your agents received.** For each skill or document marked must-read, the check has one line: "✓ Read: Database guide 4f2a91c", or "Not received". What happens when one wasn't received is your choice, as for a principle: **Send it back** (the default) sends a builder back to read it, **Block the merge** waits for an admin's **Let it merge**, and **Warn** only shows the line. Reading it and asking `can_merge` again is enough: no new commit is needed. Work that started before the mark, and pull requests no agent claimed, are never held. A must-read Mergepace can't read holds nothing, and shows under **Today › Needs you** for admins.

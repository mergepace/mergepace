---
week: 2026-12-28
kind: Mergepace now
---
- **Counts changes in a `.grok` folder as risky.** The rules, hooks and settings Grok Build reads from a `.grok` folder, in any folder of the repository, now get the same extra review as `.cursor` and the other agents' files, and a task that could change them waits for a person's allow. If you saved your own copy of the risky-files list, Rules tells you it misses this one.

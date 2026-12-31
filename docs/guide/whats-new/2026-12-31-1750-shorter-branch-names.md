---
week: 2026-12-28
kind: Mergepace now
---
- **Gives agents' branches shorter names.** The title part of a new branch is now at most 24 characters, cut between words, and never ends in a word like "and" or "the". A title that starts with `feat:`, `fix(web):` or another type gives that type once, not again in the name. Branches that already exist keep their names.

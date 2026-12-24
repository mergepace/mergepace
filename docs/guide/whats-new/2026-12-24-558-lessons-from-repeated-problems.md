---
week: 2026-12-21
kind: Mergepace now
---
- **Mergepace can try a lesson when reviews keep asking for changes in the same place.** Where an admin picked "Try changes and keep what helps", a file or folder named in the blocking findings of 3 or more pull requests in 14 days gives one lesson for builders: "Reviews often ask for changes in `<path>`: run its tests before you push." It is made from that sentence and the path only, so no review text is read or shown to an agent, and a name that isn't a plain path is dropped. It is tried like any added text (half the builder starts get it, one trial at a time), at most 10 lessons are in force for builders, a lesson your own rules already say isn't tried, and each is looked at again 90 days after it was kept.

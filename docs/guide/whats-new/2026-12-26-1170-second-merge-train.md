---
week: 2026-12-21
kind: Mergepace now
---
- **A second merge train is tested on top of the first.** While a train is tested, the next ready pull requests no longer wait for a whole test run: when 2 or more are ready and test machines are free, Mergepace tests them in a second train built on the first one's result. It merges only after the first merged in full; if the first fails or loses a pull request, the second ends and its pull requests keep their place. Set how many trains may run at once with **Trains at once** on the Rules page (`merge.trains_at_once`: Automatic, at most 2, or 1 to 4).

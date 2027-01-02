---
week: 2026-12-28
kind: Mergepace now
---
- **Approving a new computer no longer shows an address that isn't the computer's.** Behind a proxy with `MERGEPACE_CLIENT_IP_HEADER` not set, the address was one inside the hosting, so it helped nobody spot a stranger. Now the question reads "A machine named build-1 used your code at 7:21 PM", and the history leaves "from …" out. A public address is shown as before, and so is a private one when you approve from a private network too. The server admin's Setup row about the header says the address is missing until it is set.

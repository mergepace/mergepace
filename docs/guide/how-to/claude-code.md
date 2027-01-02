# How to connect a Claude Code routine

One routine on claude.ai can serve every role: Mergepace starts it when
there is work and tells each run what to do. It needs no schedule. You need
to be an admin of the repository, signed in with GitHub.

On the repository's **Agents** page, under **Add an agent**, pick
**Claude Code**. Under **Where does it run?**, **A routine on claude.ai**
(Claude Code in the cloud) is picked to begin with. Its steps show under the
choices, numbered; do them in order.

1. **The Mergepace connector.** On claude.ai open Settings, Connectors, Add
   custom connector, and paste the address shown. Skip this if you did it for
   another repository.
2. **Make one routine on claude.ai.** Press **Copy the prompt**, then **Open
   claude.ai routines**. Then, one line at a time:
   1. New task: paste the prompt. claude.ai also calls a routine a scheduled
      task.
   2. Trigger: pick API.
   3. Repository: pick this repository. Without it the runs can't work.
   4. Connectors, under **Advanced settings**: keep only Mergepace. claude.ai
      adds all of yours by default, so take the others off.
   5. Press **Create**. Copy the token now: claude.ai shows it once. If you
      lose it, press **Regenerate** on the API trigger and paste the new one
      in Mergepace.
   6. Open the menu next to its name, press **Edit**, and copy the Fire URL
      from the API trigger.
3. **Paste its Fire URL and token.** Paste them in the two fields (each name
   sits above its field). You don't type who it runs as, which roles it
   starts or (unless you want another size) the task size: they are filled
   in and shown.
4. **Save and test.** Mergepace tests the routine once: its run calls Mergepace and opens your code. Its row under **Agents › Builders** (or **Reviewers**) shows **Testing…**, then **Connected**,
   or one of two results (only one of these shows at a time):
   "Test failed: Claude Code refused the Fire URL or token" (copy both
   again and save again) or "No call-back after 5 min: check the prompt and
   the connector" (check that the routine's prompt is the one you copied
   and that the connector is added). If the run can't open your code, the row
   says **Stopped starting** and where to pick the repository; press **Test**
   once you did.

The roles come from **A ready-made team** (**Agents › Connections**, under
**Changed less often**), and the task runs as you (your GitHub
login), so there is nothing else to type. Mergepace keeps the token
encrypted and never shows it again, in a page, a log or an export.

If the page says the Fire URL can't be used, copy it again from the task's
API trigger: it starts with
`https://api.anthropic.com/v1/claude_code/routines/` and ends with `/fire`.

If the token leaks, open the routine on claude.ai, press **Edit** and
**Regenerate** the token: the old one stops working at once. Then remove it under **Agents › Builders** (or **Reviewers**)
(its row's **More**, then **Remove**) and connect the routine again with the new
token.

People with write or read-only access see the line and "Ask an admin of
this repository to connect it". On a server without sign-in with GitHub,
whoever runs it adds the task for you, with the server's API.

# How to connect a Claude Code scheduled task

One Claude Code scheduled task (a routine on claude.ai) can serve every
role: Mergepace starts it when there is work and tells each run what to do.
You need to be an admin of the repository, signed in with GitHub.

On the repository's **Agents** page, under **Add an agent**, pick
**Claude Code**. Under **Where does it run?**, **A scheduled routine** (Claude
Code in the cloud) is picked to begin with. Its steps show under the choices,
numbered; do them in order.

1. **The Mergepace connector.** Add the address shown on claude.ai once
   (Settings, then Connectors). Skip this if you did it for another
   repository.
2. **Make one routine on claude.ai.** Press **Copy the prompt**, then
   **Open claude.ai routines**. Make a new routine, paste the prompt, set the
   trigger to **API** and press **Generate token**.
   It needs no schedule: Mergepace starts it.
3. **Pick its repository.** In the routine, under **Repository**, pick this
   repository. Without it, its runs can't open the code.
4. **Paste its Fire URL and token.** Claude shows both; the token is shown
   only once. Paste them in the two fields (each name sits above its field). You don't type who it runs as,
   which roles it starts or (unless you want another size) the task size:
   they are filled in and shown.
5. **Save and test.** Mergepace tests the task once: its run calls Mergepace and opens your code. Its row under **Agents › Builders** (or **Reviewers**) shows **Testing…**, then **Connected**,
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

If the token leaks, open the task on claude.ai, press **Edit** and
**Regenerate** the token: the old one stops working at once. Then remove it under **Agents › Builders** (or **Reviewers**)
(its row's **More**, then **Remove**) and connect the task again with the new
token.

People with write or read-only access see the line and "Ask an admin of
this repository to connect it". On a server without sign-in with GitHub,
whoever runs it adds the task for you, with the server's API.

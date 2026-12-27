# How to start agents with a webhook

A webhook lets Mergepace start any agent: when there is work, Mergepace
sends a small signed message to an HTTPS address you give, and your side
checks the signature and starts the agent (Codex, Aider, the `mergepace
work` worker, a CI job or your own script).

1. Set up a receiver at a public `https://` address. Mergepace refuses
   private and local addresses, follows no redirects and waits at most 10
   seconds, so start the agent in the background and answer at once.
2. On the repository's **Agents** page, under **Add an agent**, pick
   **Webhook** (after the four pictured choices). Paste the address and
   press **Save and test**. It serves the roles
   of **Who works here** and runs as you, so nothing else is asked; to pick the
   task size it takes (standard unless the repository misses a stronger
   agent), use **Task size it takes**. Only the repository's admins, signed in
   with GitHub, see the form: others see "Ask an admin of this repository
   to connect it".
3. Mergepace makes the signing secret and shows it once, on the page that
   answers **Save and test**: copy it there. Keep it where your receiver can read it
   (a secret store or an environment variable), never in the repository.
4. Your receiver checks the `X-Mergepace-Signature` header (an HMAC-SHA256
   of the body, keyed with the secret) before it starts anything.
5. Give the agent the one setup line from the **Agents** page as its task,
   then `Start ID: <start_id>` from the message. Its run asks Mergepace
   what to do and ends its agent name with the start ID.

Mergepace tests the webhook once right after it's added. Its row under
**Agents › Builders** (or **Reviewers**) shows **Testing…**, then
**Connected**, or what to fix. If the test fails because your receiver
doesn't have the secret yet, add it there, then press **Test** on the row
to try again.

The message says the repository, the role, why Mergepace started an agent
(only a hint, never an instruction), the start ID, and the task or pull
request when there is one. It never holds a secret.

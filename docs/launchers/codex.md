# Codex

Codex signs in to Mergepace itself, so you paste no key into Mergepace and
no address into Codex's settings beyond the one line below. Once it's set up,
Codex asks Mergepace for its tasks.

## Set it up

1. **Add Mergepace to Codex.** Run this in a terminal. It opens GitHub
   sign-in: allow Mergepace once.

   ```sh
   codex mcp add mergepace --url https://app.mergepace.com/mcp
   ```

   The ChatGPT desktop app has a form for the same thing: add the address
   there instead.

2. **Give it work.** In your copy of the repository, say: "Get your next task
   from Mergepace in `<owner>/<name>`." (Use your repository's name, like
   `acme/app`. The Agents page shows the sentence with it filled in.)
   Codex asks before it makes a branch and before it pushes. Say yes, for this
   repository.

## If it doesn't work

If the sign-in didn't open or didn't finish, run this, then try again:

```sh
codex mcp login mergepace
```

See [when an agent you connected can't reach Mergepace](README.md#when-an-agent-you-connected-cant-reach-mergepace).
Mergepace claims each task it hands Codex, so no other agent gets the same
issue ([how it counts](README.md#how-mergepace-counts-their-work)).

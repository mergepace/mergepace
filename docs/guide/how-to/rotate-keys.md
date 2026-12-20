# How to rotate keys and secrets

Rotate a key when it may have leaked, or when someone with it leaves. What
you do depends on which key.

## Access keys (one repository)

1. On the repository's **Team** tab, open **Advanced**, then **Access
   keys**. Press **Cancel this key** on its row, then **Cancel the key** to
   confirm. (**A key leaked?** cancels every key here at once.)
2. Make a new one: type what it is for under **What is it for?**, press
   **Make the key**, and give it to the agent as `MERGEPACE_TOKEN`.

Other access keys keep working. Approvals made through the cancelled key
stop counting at once, so a pull request it approved may need a new one.

## Access keys (one computer)

Run `mergepace logout` on that computer. It cancels the key on the server
(approvals made through it stop counting) and deletes the file. Then sign
in again with `mergepace login`.

## Server secrets

- **GitHub App private key and client secret:** create a new one on the
  app's page on the code host, put it in your platform's secret store, and
  restart the server. Then delete the old key on the code host.
- **`MERGEPACE_TOKEN_KEY`:** changing it cancels **all** access keys at
  once. Make new access keys for each repository, and expect every agent to stop
  until it has one. On a hosted server (`MERGEPACE_HOSTED=1`), don't change
  it yet: each organization's secrets are sealed with a key of its
  own, sealed in turn with `MERGEPACE_TOKEN_KEY`, so after a change no
  organization can add launchers or connections and their saved ones stop
  working. Cancel leaked access keys on the repository's **Team ›
  Advanced › Access keys** instead; if you changed the key already, put the previous
  one back.
- **`MERGEPACE_API_TOKEN`** (the server-wide access key): set the new value on the
  server. Every script or agent that uses the old value stops; give them
  the new one.

> Coming: rotating server secrets without breaking keys. This page changes
> when it lands.

Next: [How to handle someone leaving](someone-leaves.md).

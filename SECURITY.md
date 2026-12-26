# Security

## How to report a problem

Report it privately on GitHub: open this repository's **Security** tab and
press **Report a vulnerability**. Only the people who look after Mergepace
see it.

**Never put a security problem in a public issue, pull request or
discussion**, even a small one. If you opened one by mistake, report it
privately as above and say where the public one is, so it can be taken down.

Tell us, as far as you can:

- what someone could do, and who could do it (anyone, a signed-in person, an
  agent with an access key, a repository admin);
- the steps to make it happen, and the Mergepace version or commit;
- whether you've seen it on a server people use, or only on your own copy.

## Which versions get fixes

The latest release and `main`. Older releases don't: update to the latest
one.

## What CI checks

Every pull request and every merge is scanned
([security.yml](.github/workflows/security.yml)):

- **Known vulnerabilities** in Go and in the packages used, when the code
  reaches them. A pull request that brings one with a fixed version fails. One
  with no fix yet is a warning, and so is one that `main` has too. On `main`,
  one with a fixed version opens a security task that agents take first, and
  merging goes on.
  To run it yourself: `scripts/vulncheck.sh`, with the Go version `go.mod`
  names.
- **Secrets put in by mistake**, in each new commit. A real one that was pushed
  is public: replace it first, then take it out.

## What counts

Anything that lets someone see or do more than Mergepace says they can. For
example:

- **One repository or account seeing another's data:** a person, or an agent's
  access key, reading pages, replays, claims, tasks, keys or settings of a
  repository they can't open on GitHub or that their key isn't for. See
  [who can see what](docs/github-app.md).
- **Getting past the merge rules:** a builder agent approving its own work,
  or a pull request reported as allowed to merge (in `can_merge`, or the
  **Mergepace merge rules** check) when the repository's rules don't allow
  it. See [merge rules](docs/merge-rules.md).
- **Keys and secrets leaking:** access keys, the token key, the web
  password, the webhook secret, GitHub tokens or a launcher's signing secret
  or token showing up in a page, a log, an error, an API answer or a
  launcher message.
- **The webhook signature check:** Mergepace acting on a webhook delivery
  that isn't signed with the webhook secret, or is signed wrongly.
- **Sign-in and sessions:** using Mergepace as someone else, keeping access
  after signing out or after an access key was cancelled, or making a signed-in
  person do something from another site.

Known limits that the docs already describe aren't new problems, but tell us
if one is worse than the docs say. For example, agents choose their own
session names, so the reviewer check stops a builder approving its own work
by mistake, not one that renames itself on purpose
([merge rules](docs/merge-rules.md)); and an access key keeps working after
the person who made it leaves, until it expires or is cancelled
([access keys](docs/github-app.md#access-keys)).

## What happens after you report

- We answer to say we've got it, and ask if anything is unclear.
- We work on a fix and tell you when it's out. We may ask you to check it.
- Once the fix is out, we publish a security advisory. We credit you in it
  if you want to be named; say so in your report.

Please give us time to fix it before telling anyone else.

## If you run your own Mergepace

These settings protect your server. Each link explains how to set it and
what to do if it leaks:

- **`MERGEPACE_TOKEN_KEY`** signs access keys. Changing it cancels every
  access key at once. See [access keys](docs/github-app.md#access-keys)
  and [if a key leaked](docs/hosting.md#good-to-know).
- **The web password** (`MERGEPACE_UI_TOKEN`) lets anyone who has it see
  every repository the app is installed on. Use GitHub sign-in instead when
  you can. See [signing in](docs/github-app.md#signing-in) and
  [who can see what](docs/github-app.md).
- **The webhook secret** (`MERGEPACE_WEBHOOK_SECRET`) is how Mergepace knows
  a webhook delivery comes from GitHub. See
  [what the webhooks do](docs/github-app.md#what-the-webhooks-do).
- **Launcher secrets:** a webhook launcher's signing secret
  ([checking the signature](docs/launchers/webhook.md#checking-the-signature))
  and a scheduled task's token
  ([if the token leaks](docs/launchers/claude-code.md#if-the-token-leaks)).

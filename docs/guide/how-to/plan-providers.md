# How to sell plans on a shared server

This page is for whoever runs a Mergepace server for other people. A
server you run for yourself needs none of it.

A shared server can cap how many agent pull requests each workspace
merges in a month (`org_limits.merges_per_month` in the server file). A
**plan provider** lets a workspace pay for a bigger cap, or for none.
Mergepace ships no provider and no prices: you write one small adapter
and register it.

## What an adapter does

An adapter is a Go package that implements `plans.Provider`
(`internal/integration/plans`) and calls `plans.Registry.Register` at
start-up:

- `Checkout(org, plan)` returns the address where someone starts or
  changes the workspace's plan (`plan` is your own plan key, or empty
  for your default).
- `Portal(org)` returns the address where the paying person manages the
  plan.
- `Verify(request)` checks the webhook's signature and returns the change:
  the workspace, its new `Plan` (name, merged pull requests a month
  with 0 for no cap, the checks with the hosted model included each
  month, `Paid` when the workspace pays for it, and `CompanySignIn`
  and `AuditLog` when it includes company sign-in and the audit log
  download) and when it took effect. Anything it can't verify is an error, and nothing changes; a
  verified event that changes no plan is `plans.ErrIgnored`.
- Set `Ref` to your own reference for what the plan comes from (a
  subscription), and `Ends` on an event that ends it (cancelled, unpaid).
  An ending applies only to the plan in force, so ending an old
  subscription after moving to a new one changes nothing.
- Optionally, `Choices()` (`plans.Chooser`) lists your plans and billing
  periods, each with your plan key and its button's words (one short
  line, up to 60 characters). Settings › Plan then shows the first as the
  button, and the rest under **Other plans**, to a workspace that
  doesn't pay yet; without it, one **Upgrade** opens your default.
- `org` is the paying account's own reference: its code host and its ID
  there, never its name, which can change. Store it with your provider
  exactly as you get it, and give it back in `Verify`.

Run the conformance kit in your adapter's tests: `planstest.Run(t, yourProvider)`.
It checks your `Spec`, that `Checkout` and `Portal` give `https://`
addresses, that a signed event reads back as the change it carries, and
that an unsigned or tampered one is refused without the signature in the
error. If `Checkout` or `Portal` calls your provider's API, make those
calls through `integration.Client` and run `integrationtest.Run` on them
too (see [Integrations](../../integrations.md)).

## Turning it on

1. Name your adapter in the server's own file and restart:

   ```yaml
   plans:
     provider: <name>
   ```

   A name no adapter registered stops the server at start, saying what to
   fix. A server that still sets `MERGEPACE_PLANS_PROVIDER` keeps working:
   it is read only when the file names no provider.
2. Point the provider's webhooks at `https://<your server>/hooks/plans/<name>`.

Plans are saved in the database, so they stay off on a server without
`DATABASE_URL`.

Keys and webhook secrets come from your secret manager through the
environment, read once at start-up by your adapter. Never put them in the
server file, never log them, and send them only to your provider.

## What Mergepace does with a plan

- A workspace's saved plan sets its monthly cap. The server file's
  `unlimited` for a workspace always wins.
- **Settings › Plan** lists each of the person's workspaces with its
  plan, its use this month and **Upgrade** (or **Manage plan** once it
  pays); from 80% of the cap, All repositories shows **Upgrade** too. Only
  admins can use them. A workspace that pays goes to your portal,
  never to a second checkout.
- When a plan's cap gets bigger (0, no cap, is the biggest), the month's
  grace starts afresh: a workspace that used its 7 days and then
  upgrades gets 7 more at the new cap. A renewal, a downgrade or a
  cancellation keeps the grace already running.
- With a provider turned on, a workspace with no saved plan has no
  checks with the hosted model (it can add its own model key in **Agents › AI helper**).
  A plan's checks replace `recovery.checks_a_month` for the hosted model.
- If Mergepace can't read a workspace's plan, it holds new work for
  that workspace until it can (fail closed), and All repositories says
  so. Merges, reviews and fixes go on.
- Plans are kept by the account's name. If an account is
  renamed on the code host, its plan stays under the old name: move it by
  sending a plan change for the new name from your provider.
- Each event is applied once: a resent event changes nothing, and an event
  older than the saved plan doesn't undo a newer one.
- Merges into public repositories never count toward the cap.
- Company sign-in and the audit log download are off on a plan unless
  your adapter sets `CompanySignIn` and `AuditLog`; a plan saved before
  they existed has both off, and so does a workspace with no saved
  plan. The server file's `unlimited` for a workspace includes both.
  Without one, setting up a company sign-in for the first time and
  `GET /api/v1/export?what=audit` are refused, saying what's missing and
  that an admin changes the plan on Settings › Plan; a plan that can't be
  read says to try again in a minute. A company sign-in already set up
  keeps working, can still be changed and removed, and "Require this
  sign-in" stays as it was. Recent changes, the `events` and `usage`
  downloads and deleting an account's data stay on every plan, and
  audit entries are recorded on every plan.

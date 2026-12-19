# How to sell plans on a shared server

This page is for whoever runs a Mergepace server for other people. A
server you run for yourself needs none of it.

A shared server can cap how many agent pull requests each organization
merges in a month (`org_limits.merges_per_month` in the server file). A
**plan provider** lets an organization pay for a bigger cap, or for none.
Mergepace ships no provider and no prices: you write one small adapter
and register it.

## What an adapter does

An adapter is a Go package that implements `plans.Provider`
(`internal/integration/plans`) and calls `plans.Registry.Register` at
start-up:

- `Checkout(org, plan)` returns the address where someone starts or
  changes the organization's plan (`plan` is your own plan key, or empty
  for your default).
- `Portal(org)` returns the address where the paying person manages the
  plan.
- `Verify(request)` checks the webhook's signature and returns the change:
  the organization, its new `Plan` (name, merged pull requests a month
  with 0 for no cap, and the checks with the hosted model included each
  month) and when it took effect. Anything it can't verify is an error,
  and nothing changes; a verified event that changes no plan is
  `plans.ErrIgnored`.

Run the conformance kit in your adapter's tests: `planstest.Run(t, yourProvider)`.

## Turning it on

1. Set `MERGEPACE_PLANS_PROVIDER` to your adapter's name and restart.
2. Point the provider's webhooks at `https://<your server>/hooks/plans/<name>`.

Keys and webhook secrets come from your secret manager through the
environment, read once at start-up by your adapter. Never put them in the
server file, never log them, and send them only to your provider.

## What Mergepace does with a plan

- An organization's saved plan sets its monthly cap. The server file's
  `unlimited` for an organization always wins.
- Each event is applied once: a resent event changes nothing, and an event
  older than the saved plan doesn't undo a newer one.
- Merges into public repositories never count toward the cap.

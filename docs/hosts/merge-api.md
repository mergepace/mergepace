# Can Mergepace use the code host's newer merge API?

Today Mergepace merges a pull request with one call to GitHub's
long-standing merge endpoint (`internal/github/merge.go`). It sends the
exact commit it checked, and GitHub refuses the merge if the pull
request has moved on since. GitHub has announced a newer, asynchronous
merge API (announcement: `https://github.blog/changelog/2026-10-01-github-async-merge-api-generally-available`).
This page answers three questions about it before anyone changes
anything.

**How these answers were made.** Each answer has to come from GitHub's
own documentation, quoted. When this page was written, the announcement
and the API reference could not be opened from the environment that
wrote it (the address was not reachable), so nothing below is quoted.
Where the documentation could not be read, the answer is "unknown", and
unknown counts as no.

## 1. Can it merge only the exact commit that was approved?

Unknown. No documentation could be read, so it isn't known whether the
newer API takes a head commit and refuses when the pull request moved.
Today's endpoint does, and Mergepace relies on it. Without the same
guarantee, Mergepace stays on today's endpoint.

Source: none (documentation not readable).

## 2. How does it report a refusal, and how long can an answer take?

Unknown. It isn't known whether a refusal comes back at once, by
polling or by a webhook, or how long an answer can take. So it can't be
judged against "events first, not timers": a design that has to poll a
result on a timer would not fit.

Source: none (documentation not readable).

## 3. What does an Enterprise server without it do?

Unknown. It isn't known whether GitHub Enterprise Server offers the
newer API, or what it does when the API is missing. If Mergepace ever
used it, it would have to fall back to today's endpoint on any server
that answers "not found" or "not supported".

Source: none (documentation not readable).

## Decision

Nothing changes in Mergepace: no code, setting or check, and nothing
gets looser. To reopen this, someone with access to GitHub's
documentation writes the three answers above with quotes, and this page
is updated. Only if every answer is yes would a follow-up task be
filed, and its change would stay inside the GitHub adapter
(`internal/github`).

Decision: stay

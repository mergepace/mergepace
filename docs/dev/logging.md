# Which level a log line gets

Pick the level by what the line says about the feature, not by how bad it feels.

- **Error:** something was lost, or a feature doesn't work and trying again won't fix it. A person has to change something. Log it once for each state, not on every try.
- **Warning:** Mergepace tries again, or falls back to something that works. Nothing is lost.
- **Info:** what normally happens.

Errors are what Mergepace opens issues from, so a broken feature logged below Error goes unseen.

Examples:

- Error: the helper answered 401 (a wrong key): `askwho.Chooser.Ask` logs it once, and again only after the helper has answered or the refusal changes.
- Error: a background job failed `duework.BrokenAfter` (5) times in a row, logged on the fifth failure only.
- Error: a background job couldn't be registered, so it never runs.
- Warning: a background job failed once or twice; it is tried again with a longer wait.
- Warning: a service's rate limit refused a background job; it runs again just after the reset. That is never a failure, however often it happens.
- Warning: the helper answered 429 or 500; Mergepace uses the rules' words now and asks again next time.

## The "slow page" line

A `slow page` warning (an answer of a second or more) carries what it waited for: `code_host_calls`/`code_host_ms`, `db_queries`/`db_ms` and the slowest code host call by endpoint pattern (`slowest_call`). `internal/slowpage` keeps the count in the request's context; the code host client (`roundTrip`) and the database tracer call `slowpage.Begin` around each call. Anything new that waits on another service and runs inside a request calls it too. The label is an endpoint pattern, never a repository, person or address.

# Testing timeouts, retries and background work

A test that waits on the real clock passes on a quiet laptop and fails on a
busy CI runner under `-race` (#6035, #6430). Run it on fake time instead.
The guard in `internal/testclockcheck` enforces this: it fails a test that
calls `time.Sleep`, `time.After`, `time.NewTimer`, `time.NewTicker` or
`time.Tick`, sets a context timeout or a `…Wait`, `…Timeout`, `…Limit`,
`…Deadline` or `…Every` field under 5 seconds, or compares elapsed time to a
limit, unless the call is inside a `synctest.Test` bubble.

## The pattern: `synctest.Test`

```go
import "testing/synctest"

func TestRetryWaitsItsTurn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		go work(ctx)    // started inside the bubble, so it shares the fake clock
		synctest.Wait() // every goroutine in the bubble is now blocked
		// check what work did
	})
}
```

Inside the bubble:

- `time.Sleep`, timers, tickers and `context.WithTimeout` use a fake clock.
  It moves only when every goroutine in the bubble is blocked, so a 2-second
  timeout fires exactly when nothing else can run, however slow the runner.
- `synctest.Wait()` returns once every other goroutine in the bubble is
  blocked. Use it instead of polling (`for !done() { runtime.Gosched() }`) or
  a sleep to let background work finish.
- Make the channels, contexts and fakes the test waits on inside the bubble:
  a goroutine blocked on a channel made outside it doesn't count as blocked.
- The bubble ends only when every goroutine started in it has returned:
  cancel what you started (`defer stop()`).

Worked examples: `TestTrainAllowedReadsTheRuleItself`
(`internal/web/setuptrain_test.go`: `synctest.Wait` instead of polling) and
`TestSlowInstallationDoesNotBlockOthers` (`internal/ghapp/ghapp_test.go`:
deadlines on fake time, and an HTTP fake that answers in-process),
and `internal/route/needsperson_test.go`.

## What can't go in a bubble

A goroutine waiting on the network or the operating system is never
"blocked" to the bubble, so the fake clock can't move past it. Keep these
outside a bubble:

- **Real network listeners**: an `httptest.Server` (and `githubtest.NewServer`).
  When the code takes an `http.Client`, give it a `RoundTripper` that calls
  the fake handler in-process instead (`handlerTransport` in
  `internal/ghapp/ghapp_test.go`), and the test can go in a bubble. For calls
  to outside services made through `internal/integration`, use
  `internal/integration/pipetest`: a TLS server answered over in-memory pipes
  that you make inside the bubble (see `fake` in
  `internal/integration/client_test.go`).
- **The test database** (`internal/testdb`), and so most of `internal/web`'s
  page and API tests.
- Subprocesses and files watched for changes.

There, use instead:

- `settleBackground` (`Server.WaitBackground`) to wait for work the server
  does in the background;
- an injected clock (`Now func() time.Time`, a fake clock) for anything that
  reads the time;
- `pageWait` for a page's wait for a slow read;
- a wait on the event itself (a channel the fake closes when the request
  arrives), with a safety-net timeout far longer than the test needs.

If none of these fits, use one of the ways above anyway: the real-time
allow list (`internal/testclockcheck/allow/`) can't grow. The most it may
hold is 0 (`maxAllowed` in `internal/testclockcheck/max.go`), so a new line
there fails the check. Raising that number is a rule change a person
approves, never part of a test change.

## A date that runs out

A test that pins a date and reads the real clock passes until the real date
gets too far from the pinned one. Then it fails on every pull request. Give
every code path the test's own clock.

Every night, the `clock` part of `.github/workflows/stress.yml` runs all the
tests once with the clock 30 days ahead, so such a test fails there first. It
passes again at today's date, so Mergepace files a task with the test's name.
To see it yourself, run **stress** by hand with the part `clock`.

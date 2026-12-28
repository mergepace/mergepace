package safe

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func testGuard(t *testing.T) (*Guard, *[]time.Duration, *strings.Builder) {
	var waits []time.Duration
	var logs strings.Builder
	g := &Guard{
		Log:   slog.New(slog.NewTextHandler(&logs, nil)),
		Sleep: func(_ context.Context, d time.Duration) { waits = append(waits, d) },
	}
	return g, &waits, &logs
}

func TestStepPanicIsLoggedAndNextStepRuns(t *testing.T) {
	g, _, logs := testGuard(t)
	ctx := context.Background()
	if !g.Step(ctx, "job", func() { panic("boom") }) {
		t.Fatal("a panic wasn't reported")
	}
	ran := false
	if g.Step(ctx, "job", func() { ran = true }) || !ran {
		t.Fatal("the next step didn't run")
	}
	if !strings.Contains(logs.String(), "boom") || !strings.Contains(logs.String(), "stack") {
		t.Fatalf("log: %s", logs)
	}
	if g.Failures() != 1 {
		t.Fatalf("failures: %d", g.Failures())
	}
}

func TestRepeatedPanicsBackOffAndReset(t *testing.T) {
	g, waits, _ := testGuard(t)
	ctx := context.Background()
	for range 9 {
		g.Step(ctx, "job", func() { panic("x") })
	}
	w := *waits
	if w[0] != time.Second || w[1] != 2*time.Second || w[2] != 4*time.Second {
		t.Fatalf("waits: %v", w)
	}
	if w[len(w)-1] != time.Minute {
		t.Fatalf("wait never reached a minute: %v", w)
	}
	g.Step(ctx, "job", func() {}) // works: resets
	g.Step(ctx, "job", func() { panic("x") })
	if got := (*waits)[len(*waits)-1]; got != time.Second {
		t.Fatalf("wait after reset: %v", got)
	}
}

func TestFailuresCountsTheLastHour(t *testing.T) {
	g, _, _ := testGuard(t)
	now := time.Now()
	g.Now = func() time.Time { return now }
	g.Step(context.Background(), "a", func() { panic("x") })
	now = now.Add(30 * time.Minute)
	g.Step(context.Background(), "b", func() { panic("x") })
	if g.Failures() != 2 {
		t.Fatalf("got %d", g.Failures())
	}
	now = now.Add(45 * time.Minute)
	if g.Failures() != 1 {
		t.Fatalf("got %d", g.Failures())
	}
}

func TestRestartRunsAgainAfterPanic(t *testing.T) {
	g, _, _ := testGuard(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	n := 0
	g.Restart(ctx, "loop", func(context.Context) {
		n++
		if n < 3 {
			panic("x")
		}
		cancel()
	})
	if n != 3 {
		t.Fatalf("ran %d times", n)
	}
}

func TestGoRecovers(t *testing.T) {
	g, _, _ := testGuard(t)
	done := make(chan struct{})
	g.Go("job", func() {
		defer close(done)
		panic("x")
	})
	<-done // the test's own deadline is the safety net
}

func TestJobsCountsPerName(t *testing.T) {
	g := &Guard{Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Sleep: func(context.Context, time.Duration) {}}
	for _, n := range []string{"b", "a", "b"} {
		g.Step(context.Background(), n, func() { panic("x") })
	}
	got := g.Jobs()
	if len(got) != 2 || got[0] != (JobFailure{"b", 2}) || got[1] != (JobFailure{"a", 1}) || g.Failures() != 3 {
		t.Fatalf("got %+v", got)
	}
}

func TestSetLogIsSafeWhileGuardsRun(t *testing.T) {
	t.Parallel()
	g := &Guard{Sleep: func(context.Context, time.Duration) {}}
	var logs strings.Builder
	l := slog.New(slog.NewTextHandler(&logs, nil))
	done := make(chan struct{})
	go func() {
		defer close(done)
		g.SetLog(l)
	}()
	g.SetLog(l)
	g.Do("job", func() { panic("boom") })
	<-done
	if !strings.Contains(logs.String(), "boom") {
		t.Fatalf("panic not logged to the set logger: %q", logs.String())
	}
}

// Fresh gives a test an empty guard without waits, while steps of another
// test still run on it, and back gives the guard what it had (#1534).
func TestFreshWhileStepsRun(t *testing.T) {
	t.Parallel()
	waits := 0
	g := &Guard{Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Sleep: func(context.Context, time.Duration) { waits++ }}
	g.Step(context.Background(), "before", func() { panic("boom") })
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
				g.Step(context.Background(), "another test's", func() {})
			}
		}
	}()
	back := g.Fresh()
	if jobs := g.Jobs(); len(jobs) != 0 {
		t.Errorf("a fresh guard remembers %v", jobs)
	}
	g.Step(context.Background(), "during", func() { panic("boom") })
	if waits != 1 {
		t.Errorf("%d waits, want only the one before Fresh", waits)
	}
	if n := g.Failures(); n != 1 {
		t.Errorf("%d failures, want the one since Fresh", n)
	}
	back()
	close(stop)
	<-done
	if jobs := g.Jobs(); len(jobs) != 1 || jobs[0].Name != "before" {
		t.Errorf("after back: %v, want what it held before", jobs)
	}
}

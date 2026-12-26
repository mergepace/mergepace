package slowpage

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"
)

// waitsServer answers GET /r/{owner}/{name}/waits with the steps fn takes
// on the fake clock, and logs into the returned buffer.
func waitsServer(fn func(ctx context.Context, c *slowClock)) (http.Handler, *bytes.Buffer) {
	clock := &slowClock{t: time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)}
	buf := &bytes.Buffer{}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /r/{owner}/{name}/waits", func(w http.ResponseWriter, r *http.Request) {
		fn(r.Context(), clock)
	})
	return Handler(mux, clock.now, slog.New(slog.NewTextHandler(buf, nil))), buf
}

func ms(n int) time.Duration { return time.Duration(n) * time.Millisecond }

func TestSlowLineSaysWhatItWaitedFor(t *testing.T) {
	t.Parallel()
	h, buf := waitsServer(func(ctx context.Context, c *slowClock) {
		end := Begin(ctx, CodeHost, "GET pulls/*/files")
		c.add(ms(400))
		end()
		end = Begin(ctx, CodeHost, "GET commits/*/check-runs")
		c.add(ms(500))
		end()
		for range 3 {
			end = Begin(ctx, Database, "")
			c.add(ms(100))
			end()
		}
		c.add(ms(50)) // neither
	})
	getSlow(h, "/r/secretowner/secretrepo/waits")
	out := buf.String()
	for _, want := range []string{"code_host_calls=2", "code_host_ms=900", "db_queries=3", "db_ms=300",
		`slowest_call="GET commits/*/check-runs"`, "slowest_call_ms=500", "ms=1250"} {
		if !strings.Contains(out, want) {
			t.Errorf("line lacks %s: %s", want, out)
		}
	}
	for _, leak := range []string{"secretowner", "secretrepo"} {
		if strings.Contains(out, leak) {
			t.Errorf("line has %q: %s", leak, out)
		}
	}
}

func TestSideBySideCallsCountOnce(t *testing.T) {
	t.Parallel()
	h, buf := waitsServer(func(ctx context.Context, c *slowClock) {
		a := Begin(ctx, CodeHost, "GET a")
		c.add(ms(300))
		b := Begin(ctx, CodeHost, "GET b")
		c.add(ms(300))
		a() // a ran 600, b has run 300 so far
		c.add(ms(300))
		b() // b ran 600; together they were open for 900
		c.add(ms(200))
	})
	getSlow(h, "/r/o/n/waits")
	out := buf.String()
	if !strings.Contains(out, "code_host_calls=2") || !strings.Contains(out, "code_host_ms=900") || !strings.Contains(out, "ms=1100") {
		t.Fatalf("two overlapping calls should count their union (900 of 1100): %s", out)
	}
}

func TestWaitIsNeverMoreThanTheAnswer(t *testing.T) {
	t.Parallel()
	h, buf := waitsServer(func(ctx context.Context, c *slowClock) {
		Begin(ctx, CodeHost, "GET never-ends") // still open when the answer ends
		c.add(ms(1500))
	})
	getSlow(h, "/r/o/n/waits")
	out := buf.String()
	if !strings.Contains(out, "code_host_ms=1500") || !strings.Contains(out, "ms=1500") {
		t.Fatalf("an open call counts until the answer ends, no further: %s", out)
	}
}

func TestFastAnswerLogsNothingAndNoWaitsIsHarmless(t *testing.T) {
	t.Parallel()
	h, buf := waitsServer(func(ctx context.Context, c *slowClock) {
		Begin(ctx, CodeHost, "GET x")()
		c.add(ms(900))
	})
	getSlow(h, "/r/o/n/waits")
	if buf.Len() != 0 {
		t.Fatalf("0.9 s logged: %s", buf)
	}
	// With no Waits in the context, Begin does nothing and returns a safe end.
	end := Begin(context.Background(), Database, "")
	end()
	end()
}

func TestCallsAfterTheAnswerAreIgnored(t *testing.T) {
	t.Parallel()
	clock := &slowClock{t: time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)}
	w := NewWaits(clock.now)
	ctx := With(context.Background(), w)
	w.finish(time.Second)
	Begin(ctx, Database, "")()
	if tot := w.finish(time.Second); tot.DBQueries != 0 {
		t.Fatalf("a call after the answer was counted: %+v", tot)
	}
}

func TestEndCalledTwiceCountsOnce(t *testing.T) {
	t.Parallel()
	clock := &slowClock{t: time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)}
	w := NewWaits(clock.now)
	end := Begin(With(context.Background(), w), Database, "")
	clock.add(ms(200))
	end()
	end()
	if tot := w.finish(time.Second); tot.DBQueries != 1 || tot.DB != ms(200) {
		t.Fatalf("totals = %+v, want 1 query, 200 ms", tot)
	}
}

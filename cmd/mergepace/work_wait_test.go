package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	mpusage "github.com/mergepace/mergepace/internal/usage"
)

// serveAnswering runs serve against a server whose wait answers are given
// by answer (called with the number of the call), with a fake clock: sleeps
// are recorded, not waited for, and serve stops after `calls` waits.
func serveAnswering(t *testing.T, calls int, answer func(w http.ResponseWriter, n int)) (sleeps []time.Duration, warned string) {
	t.Helper()
	f := &fakeWork{auth: map[string]string{}}
	h := f.handler(t)
	var mu sync.Mutex
	n := 0
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/work/wait" {
			h.ServeHTTP(rw, r)
			return
		}
		mu.Lock()
		n++
		k := n
		mu.Unlock()
		answer(rw, k)
	}))
	defer srv.Close()
	w := newTestWorker(f, srv, "builder", nil)
	var out strings.Builder
	w.warn = &out
	w.sleep = func(_ context.Context, d time.Duration) bool {
		mu.Lock()
		defer mu.Unlock()
		sleeps = append(sleeps, d)
		if len(sleeps) >= calls {
			cancel()
			return false
		}
		return true
	}
	var wg sync.WaitGroup
	_ = w.serve(ctx, &wg, time.Hour, false, false)
	wg.Wait()
	return sleeps, out.String()
}

// #6582: a 409 with Retry-After 60 is asked again only after about 60 s,
// and its line prints once.
func TestServeWaitsOutAConflictAndSaysItOnce(t *testing.T) {
	t.Parallel()
	sleeps, warned := serveAnswering(t, 3, func(w http.ResponseWriter, _ int) {
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"error":"This key is already waiting on another machine"}`))
	})
	if len(sleeps) != 3 {
		t.Fatalf("sleeps %v", sleeps)
	}
	for _, d := range sleeps {
		if d < 60*time.Second || d > 66*time.Second {
			t.Fatalf("slept %v, want about 60s", d)
		}
	}
	if got := strings.Count(warned, "already waiting on another machine"); got != 1 {
		t.Fatalf("printed %d times: %q", got, warned)
	}
}

// A 429 with Retry-After waits at least that long before asking again.
func TestServeWaitsOutTooManyWaits(t *testing.T) {
	t.Parallel()
	sleeps, _ := serveAnswering(t, 1, func(w http.ResponseWriter, _ int) {
		w.Header().Set("Retry-After", "250")
		w.WriteHeader(http.StatusTooManyRequests)
	})
	if len(sleeps) != 1 || sleeps[0] < 250*time.Second {
		t.Fatalf("sleeps %v, want one of at least 250s", sleeps)
	}
}

// #6582: a 503 with Retry-After 0 never loops: each wait is at least a
// second, and the backoff keeps growing instead of resetting.
func TestServeBacksOffFromRetryAfterZero(t *testing.T) {
	t.Parallel()
	sleeps, _ := serveAnswering(t, 12, func(w http.ResponseWriter, _ int) {
		w.Header().Set("Retry-After", "0")
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	if len(sleeps) != 12 {
		t.Fatalf("sleeps %v", sleeps)
	}
	var max time.Duration
	for _, d := range sleeps {
		if d < time.Second {
			t.Fatalf("slept %v, want at least 1s: %v", d, sleeps)
		}
		max = max2(max, d)
	}
	// Twelve answers double the backoff past what a reset to 1 s allows.
	if max <= 2*time.Second {
		t.Fatalf("the backoff never grew: %v", sleeps)
	}
}

func max2(a, b time.Duration) time.Duration {
	if a > b {
		return a
	}
	return b
}

// #1624: the final report of a run its provider refused carries the
// provider and the reset; a snapshot before it carries neither, nor an end.
func TestSendUsageCarriesAStopForCredits(t *testing.T) {
	t.Parallel()
	col := mpusage.NewCodexCollector()
	io.WriteString(col, `{"type":"error","message":"stream error: insufficient_quota"}`+"\n")
	var sent []mpusage.Report
	w := &workCmd{report: func(_ context.Context, _ string, r mpusage.Report) error { sent = append(sent, r); return nil }}
	w.cur = &runUsage{col: col, token: "mpt_START", base: mpusage.Report{Repo: "acme/app", StartID: "s-1"}}
	w.sendUsage(context.Background(), "snapshot", "")
	r, ok := w.sendUsage(context.Background(), "final", "error")
	if !ok || len(sent) != 2 || sent[1].ReportID != r.ReportID {
		t.Fatalf("sent %+v, returned %+v %v", sent, r, ok)
	}
	if s := sent[0]; s.End != "" || s.Provider != "" || s.ResetsAt != "" {
		t.Fatalf("snapshot: %+v", s)
	}
	if r.End != mpusage.EndPlanLimit || r.Provider != "openai" || r.ResetsAt != "" {
		t.Fatalf("final: %+v", r)
	}
	if p := r.Validate(time.Now()); len(p) != 0 {
		t.Fatalf("the report would be refused: %q", p)
	}
	if line := creditLine(r); !strings.Contains(line, "tries again in 30 minutes") {
		t.Fatalf("line: %q", line)
	}
	if line := creditLine(mpusage.Report{End: "error"}); line != "" {
		t.Fatalf("another end: %q", line)
	}
}

// Confirming a start says which agent the worker runs, as people read its
// name, and the machine it runs on (#1800); a command that isn't a known
// agent says no agent, and a machine with no known name says none.
func TestAckSaysTheAgent(t *testing.T) {
	t.Parallel()
	for agent, want := range map[string]string{"claude": "Claude Code", "codex": "Codex", "./my-agent.sh": ""} {
		got := (&workCmd{agent: agent}).ackBody("s-0000abcd")
		if _, sent := got["machine"]; got["start_id"] != "s-0000abcd" || got["agent"] != want || sent {
			t.Errorf("%s: %v, want agent %q and no machine", agent, got, want)
		}
	}
	if got := (&workCmd{agent: "codex", machine: "build-1"}).ackBody("s-0000abcd"); got["machine"] != "build-1" || got["agent"] != "Codex" {
		t.Errorf("on build-1: %v, want Codex on build-1", got)
	}
}

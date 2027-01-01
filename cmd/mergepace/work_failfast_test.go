package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestFailFastBackoffDoublesToItsLimit(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	f := &failFast{now: func() time.Time { return now }}
	want := []time.Duration{5 * time.Minute, 10 * time.Minute, 20 * time.Minute, 40 * time.Minute, 80 * time.Minute, 2 * time.Hour, 2 * time.Hour}
	for i, w := range want {
		if got := f.note(); got != w {
			t.Fatalf("fast end %d: waits %s, want %s", i+1, got, w)
		}
	}
	if f.left() != 2*time.Hour {
		t.Fatalf("left %s, want 2h", f.left())
	}
	now = now.Add(time.Hour)
	if f.left() != time.Hour {
		t.Fatalf("left %s an hour later, want 1h", f.left())
	}
	f.worked()
	if f.left() != 0 || f.note() != failBackoffMin {
		t.Fatal("a run that worked must end the streak")
	}
	var none *failFast // a worker built by hand never waits
	if none.note() != 0 || none.left() != 0 || !none.pause(context.Background(), io.Discard) {
		t.Fatal("a nil backoff must do nothing")
	}
}

func TestAgentWhyReadsTheLastMessageAndDeniedTools(t *testing.T) {
	t.Parallel()
	tail := `{"type":"system"}
not json
{"type":"result","result":"I can't run git without permission.","permission_denials":[{"tool_name":"WebFetch"},{"tool_name":"WebFetch"},{"tool_name":"bad name; rm -rf"},{"tool_name":"mcp__x__y"}]}
`
	last, denied := agentWhy(tail)
	if last != "I can't run git without permission." || strings.Join(denied, ",") != "WebFetch,mcp__x__y" {
		t.Fatalf("last %q, denied %v", last, denied)
	}
	if last, _ := agentWhy(`{"event":"result","result":{"status":"SUCCESS","response":"Nothing to change."}}`); last != "Nothing to change." {
		t.Fatalf("the message in a result object: %q", last)
	}
	line := fastEndLine(20*time.Second, errors.New("exit status 1"), last, denied, 5*time.Minute)
	for _, want := range []string{"ended with an error (exit status 1)", "after 20s", "I can't run git", "WebFetch, mcp__x__y", "5m0s"} {
		if !strings.Contains(line, want) {
			t.Fatalf("%q lacks %q", line, want)
		}
	}
	if strings.Contains(line, "rm -rf") {
		t.Fatalf("a denied name that isn't a tool name was printed: %q", line)
	}
}

func TestTailBufKeepsTheEnd(t *testing.T) {
	t.Parallel()
	b := &tailBuf{max: 5}
	b.Write([]byte("abc"))
	b.Write([]byte("defg"))
	if b.String() != "cdefg" {
		t.Fatalf("got %q", b.String())
	}
}

// fastWork runs one builder start whose agent ends at once, as run says;
// its claim is held unless gone.
func fastWork(t *testing.T, gone bool, run func() error) (*fakeWork, *workCmd, *bytes.Buffer) {
	t.Helper()
	f := &fakeWork{auth: map[string]string{}, work: true}
	h := f.handler(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/renew" {
			if gone {
				w.WriteHeader(http.StatusNotFound)
				io.WriteString(w, `{"error":"No active claim"}`)
				return
			}
			io.WriteString(w, `{"renewed":true}`)
			return
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	var out bytes.Buffer
	w := newTestWorker(f, srv, "builder", func(_ context.Context, _ []string, _ []string, _ string, o io.Writer) error {
		io.WriteString(o, `{"type":"result","result":"Stopped.","permission_denials":[{"tool_name":"WebFetch"}]}`+"\n")
		return run()
	})
	w.out = &out
	w.ff = newFailFast()
	return f, w, &out
}

// A worker whose agent fails at once takes one task, gives its claim back
// as one from a broken agent (the server doesn't count it against the
// task), says why on the machine and then waits (#6509).
func TestWorkAgentThatFailsAtOnceBacksOff(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]func() error{
		"exit 1":       func() error { return errors.New("exit status 1") },
		"a normal end": func() error { return nil },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, w, out := fastWork(t, false, run)
			w.ff.now = func() time.Time { return time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC) }
			err := w.pass(context.Background())
			if name == "exit 1" && err == nil {
				t.Fatal("an agent that exits 1 is still an error of the run")
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			rel := f.sent["/api/v1/release"]
			if rel == nil || rel["ended_fast"] != true || rel["lease_id"] != "L1" {
				t.Fatalf("release %v, calls %v: want the claim given back with ended_fast", rel, f.calls)
			}
			if w.ff.left() != failBackoffMin {
				t.Fatalf("backoff %s, want %s", w.ff.left(), failBackoffMin)
			}
			for _, want := range []string{"nothing done", "Stopped.", "WebFetch"} {
				if !strings.Contains(out.String(), want) {
					t.Fatalf("output lacks %q:\n%s", want, out)
				}
			}
		})
	}
}

// An agent that works a while (past agentFailFast), or whose claim is
// already given back, counts as today: no fast end, no backoff.
func TestWorkAgentThatWorkedIsNotAFastEnd(t *testing.T) {
	t.Parallel()
	f, w, _ := fastWork(t, true, func() error { return nil }) // claim given back by the agent
	if err := w.pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	if f.sent["/api/v1/release"] != nil || w.ff.left() != 0 {
		t.Fatalf("a claim the agent gave back is no fast end: release %v, backoff %s", f.sent["/api/v1/release"], w.ff.left())
	}
	f.mu.Unlock()

	// Past agentFailFast, whatever the claim says.
	f2, w2, _ := fastWork(t, false, func() error { return nil })
	w2.ff.note() // an earlier fast end
	ctx := withClaim(context.Background(), "L1")
	if w2.fastEnded(ctx, "mpt_START", agentFailFast+time.Second, nil, "", "") {
		t.Fatal("an agent that ran past agentFailFast is no fast end")
	}
	if w2.ff.left() != 0 {
		t.Fatalf("a run that worked must end the streak, left %s", w2.ff.left())
	}
	f2.mu.Lock()
	defer f2.mu.Unlock()
	if f2.sent["/api/v1/release"] != nil {
		t.Fatal("nothing was given back")
	}
}

// While backing off, the worker waits before it asks for work.
func TestWaitOffersWaitsOutTheBackoff(t *testing.T) {
	t.Parallel()
	_, w, out := fastWork(t, false, func() error { return nil })
	w.ff.note()
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // the wait ends at once; what matters is that it was entered
	if offers, err := w.waitOffers(ctx); offers != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("offers %v, err %v: the backoff must come before asking for work", offers, err)
	}
	if !strings.Contains(out.String(), "takes no new work") {
		t.Fatalf("output: %q", out)
	}
}

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// aliveFunc is an http.RoundTripper answering in memory, so a worker's
// signs run inside a synctest bubble.
type aliveFunc func(*http.Request) (int, string)

func (f aliveFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	code, body := f(r)
	return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}, Request: r}, nil
}

func aliveWorker(f aliveFunc) (*workCmd, *bytes.Buffer) {
	out := &bytes.Buffer{}
	return &workCmd{key: workerKey{Server: "http://mp.test", Token: "mpt_WORKER", Role: "builder"}, out: out, client: &http.Client{Transport: f}}, out
}

// A sign as the run starts, then once a minute while it goes on, with the run's own start key;
// none once the run ends.
func TestAliveSendsOnceAMinuteWithTheStartKey(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		var signs []string
		w, _ := aliveWorker(func(r *http.Request) (int, string) {
			mu.Lock()
			defer mu.Unlock()
			if r.URL.Path != "/api/v1/work/alive" || r.Method != http.MethodPost {
				t.Errorf("asked %s %s", r.Method, r.URL.Path)
			}
			signs = append(signs, r.Header.Get("Authorization"))
			return http.StatusOK, `{"status":"working"}`
		})
		ctx, done := w.keepAlive(t.Context(), "mpt_START", "b-s-1", "acme/app")
		time.Sleep(3*time.Minute + 30*time.Second)
		synctest.Wait()
		mu.Lock()
		got := append([]string(nil), signs...)
		mu.Unlock()
		if len(got) != 4 || got[0] != "Bearer mpt_START" {
			t.Fatalf("signs after 3.5 minutes: %v, want 4 with the start key", got)
		}
		if ctx.Err() != nil {
			t.Fatal("the run's context ended while its task was its own")
		}
		if done() {
			t.Fatal("done says gone")
		}
		time.Sleep(5 * time.Minute)
		synctest.Wait()
		mu.Lock()
		defer mu.Unlock()
		if len(signs) != 4 {
			t.Fatalf("%d signs after the run ended, want none", len(signs)-4)
		}
	})
}

// When Mergepace answers that the task went to the next agent, the run's
// context ends (its agent with it), the worker says so once, and no more
// signs are sent.
func TestAliveEndsTheAgentWhenItsTaskWasGivenBack(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		n := 0
		w, out := aliveWorker(func(*http.Request) (int, string) {
			mu.Lock()
			defer mu.Unlock()
			n++
			if n < 2 {
				return http.StatusOK, `{"status":"working"}`
			}
			return http.StatusOK, `{"status":"given_back","message":"x"}`
		})
		ctx, done := w.keepAlive(t.Context(), "mpt_START", "b-s-1", "acme/app")
		time.Sleep(10 * time.Minute)
		synctest.Wait()
		if ctx.Err() == nil {
			t.Fatal("the run's context goes on after its task was given back")
		}
		if !done() {
			t.Fatal("done doesn't say gone")
		}
		mu.Lock()
		defer mu.Unlock()
		if n != 2 {
			t.Fatalf("%d signs, want 2: none after the answer", n)
		}
		if got := out.String(); strings.Count(got, "went quiet") != 1 || !strings.Contains(got, "b-s-1 worked on acme/app") {
			t.Fatalf("worker said %q", got)
		}
	})
}

// A network loss ends nothing: signs go on. An older server that doesn't
// know the route gets no more, and the run goes on.
func TestAliveGoesOnThroughALossAndStopsForAnOlderServer(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		code  int
		body  string
		signs int
	}{
		{"server unreachable", http.StatusBadGateway, `{"error":"down"}`, 5},
		{"older server", http.StatusNotFound, `404 page not found`, 1},
		{"older server's refusal", http.StatusForbidden, `{"error":"Only a computer's own key can do this."}`, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var mu sync.Mutex
				n := 0
				w, out := aliveWorker(func(*http.Request) (int, string) {
					mu.Lock()
					defer mu.Unlock()
					n++
					return c.code, c.body
				})
				ctx, done := w.keepAlive(t.Context(), "mpt_START", "b-s-1", "acme/app")
				time.Sleep(4*time.Minute + 30*time.Second)
				synctest.Wait()
				if ctx.Err() != nil || done() || out.Len() != 0 {
					t.Fatalf("the run ended (%v) or the worker said %q", ctx.Err(), out.String())
				}
				mu.Lock()
				defer mu.Unlock()
				if n != c.signs {
					t.Fatalf("%d signs, want %d", n, c.signs)
				}
			})
		})
	}
}

// A run a person stopped ends as the renewal's stop does.
func TestAliveEndsAStoppedRun(t *testing.T) {
	t.Parallel()
	w, _ := aliveWorker(func(*http.Request) (int, string) {
		b, _ := json.Marshal(map[string]string{"error": "Stopped by a person: someone stopped this run on Agents in Mergepace."})
		return http.StatusForbidden, string(b)
	})
	ans, why := w.sendAlive(context.Background(), "mpt_START")
	if ans != aliveGone || why != goneStopped {
		t.Fatalf("answer %v why %q, want gone by a person", ans, why)
	}
	if line := aliveGoneLine("b-s-1", "acme/app", goneStopped); !strings.HasPrefix(line, "A person stopped b-s-1 on acme/app") {
		t.Fatalf("line %q", line)
	}
}

// A run whose agent stopped calling Mergepace is ended in those words: its
// computer was awake.
func TestAliveSaysTheRunStalled(t *testing.T) {
	t.Parallel()
	w, _ := aliveWorker(func(*http.Request) (int, string) {
		return http.StatusOK, `{"status":"given_back","why":"stalled","message":"x"}`
	})
	ans, why := w.sendAlive(context.Background(), "mpt_START")
	if ans != aliveGone || why != goneStalled {
		t.Fatalf("answer %v why %q, want gone as stalled", ans, why)
	}
	if line := aliveGoneLine("b-s-1", "acme/app", why); !strings.HasPrefix(line, "b-s-1 stopped calling Mergepace while it worked on acme/app") || strings.Contains(line, "quiet") {
		t.Fatalf("line %q", line)
	}
}

// A computer that wakes up: the wall clock jumped while the ticks stood
// still, so the next look sends at once rather than a minute later.
func TestAliveSendsAtOnceWhenTheComputerWakesUp(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		var asleep time.Duration // wall-clock time the computer slept
		sent := 0
		now := func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			return time.Now().Add(asleep)
		}
		send := func(context.Context) (aliveAnswer, goneWhy) {
			mu.Lock()
			defer mu.Unlock()
			sent++
			return aliveOK, ""
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			aliveLoop(ctx, aliveEvery, aliveLook, now, send, func(goneWhy) { t.Error("gone") })
		}()
		time.Sleep(30 * time.Second)
		synctest.Wait()
		mu.Lock()
		if sent != 1 {
			t.Errorf("%d signs in the first 30 seconds, want the one sent at once", sent)
		}
		asleep = 20 * time.Minute
		mu.Unlock()
		time.Sleep(aliveLook)
		synctest.Wait()
		mu.Lock()
		if sent != 2 {
			t.Errorf("%d signs after waking up, want 2", sent)
		}
		mu.Unlock()
		cancel()
		<-done
	})
}

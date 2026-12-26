package presses

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mergepace/mergepace/internal/weakspot"
)

const form = "POST /r/{owner}/{name}/settings"

type bench struct {
	c   *Counter
	h   http.Handler
	now time.Time
}

func newBench() *bench {
	b := &bench{now: time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)}
	b.c = New(func() time.Time { return b.now })
	mux := http.NewServeMux()
	answer := func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		ms, _ := strconv.Atoi(r.Header.Get("Took"))
		b.now = b.now.Add(time.Duration(ms) * time.Millisecond)
		code, _ := strconv.Atoi(r.Header.Get("Answer"))
		w.WriteHeader(max(code, 200))
	}
	for _, p := range []string{form, "GET /r/{owner}/{name}/today", "GET /r/{owner}/{name}/changes", "POST /api/v1/r/{owner}/{name}", "GET /admin"} {
		mux.HandleFunc(p, answer)
	}
	b.h = b.c.Handler(mux, func(r *http.Request) string { return r.Header.Get("Who") })
	return b
}

func (b *bench) send(method, path, body string, headers ...string) {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Who", "ann")
	for i := 0; i < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	b.h.ServeHTTP(httptest.NewRecorder(), r)
}

func (b *bench) got() map[weakspot.Spot]weakspot.Tally {
	out := map[weakspot.Spot]weakspot.Tally{}
	for _, d := range b.c.Take() {
		for _, c := range d.Counts {
			if d.Repo != "octo/secret-app" || strings.Contains(c.Spot.What, "secret") {
				panic("a name is kept: " + c.Spot.What)
			}
			out[c.Spot] = c.Tally
		}
	}
	return out
}

func TestRefused(t *testing.T) {
	t.Parallel()
	b := newBench()
	for i, code := range []string{"200", "422", "422", "409", "401", "403", "404", "429", "500"} {
		b.send("POST", "/r/Octo/Secret-App/settings", "v="+strconv.Itoa(i), "Answer", code)
	}
	got := b.got()
	for what, want := range map[string]weakspot.Tally{form + " 422": {Count: 2, Chances: 5}, form + " 409": {Count: 1, Chances: 5}, form + " 400": {Chances: 5}, form + " repeated": {Chances: 5}} {
		if got[weakspot.Spot{Kind: weakspot.PressFailed, What: what}] != want {
			t.Errorf("%s: %+v, want %+v", what, got[weakspot.Spot{Kind: weakspot.PressFailed, What: what}], want)
		}
	}
	if len(b.got()) != 0 {
		t.Error("counts are given twice")
	}
}

func TestRepeated(t *testing.T) {
	t.Parallel()
	spot := weakspot.Spot{Kind: weakspot.PressFailed, What: form + " repeated"}
	for name, c := range map[string]struct {
		bodies []string
		who    []string
		gap    time.Duration
		want   int
	}{
		"3 the same":       {[]string{"a", "a", "a"}, []string{"ann", "ann", "ann"}, time.Second, 1},
		"6 the same":       {[]string{"a", "a", "a", "a", "a", "a"}, []string{"ann", "ann", "ann", "ann", "ann", "ann"}, time.Second, 2},
		"another each":     {[]string{"n=1", "n=2", "n=3"}, []string{"ann", "ann", "ann"}, time.Second, 0},
		"two people":       {[]string{"a", "a", "a"}, []string{"ann", "bob", "ann"}, time.Second, 0},
		"over two minutes": {[]string{"a", "a", "a"}, []string{"ann", "ann", "ann"}, 40 * time.Second, 0},
	} {
		b := newBench()
		for i, body := range c.bodies {
			b.send("POST", "/r/octo/secret-app/settings", body, "Who", c.who[i])
			b.now = b.now.Add(c.gap)
		}
		if got := b.got()[spot]; got.Count != c.want || got.Chances != len(c.bodies) {
			t.Errorf("%s: %+v, want %d", name, got, c.want)
		}
	}
}

func TestSlow(t *testing.T) {
	t.Parallel()
	b := newBench()
	b.send("GET", "/r/octo/secret-app/today?q=secret", "", "Took", "2001")
	b.send("GET", "/r/octo/secret-app/today", "", "Took", "2000")
	b.send("GET", "/r/octo/secret-app/today", "", "Took", "9000", "Answer", "404")
	b.send("GET", "/r/octo/secret-app/today", "", "Took", "9000", "HX-Request", "true")
	b.send("GET", "/r/octo/secret-app/changes", "", "Took", "9000")
	b.send("GET", "/r/octo/secret-app/today", "", "Took", "9000", "Who", "")
	b.send("POST", "/api/v1/r/octo/secret-app", "", "Answer", "422")
	b.send("GET", "/admin", "", "Took", "9000")
	got := b.got()
	if len(got) != 1 || got[weakspot.Spot{Kind: weakspot.SlowPage, What: "GET /r/{owner}/{name}/today"}] != (weakspot.Tally{Count: 1, Chances: 2}) {
		t.Errorf("%+v, want one slow page of two", got)
	}
}

func TestMemoryIsBounded(t *testing.T) {
	t.Parallel()
	b := newBench()
	for i := range maxPeople + 10 {
		b.c.repeated(strconv.Itoa(i), "/", 0, b.now)
		b.c.add(Key{Repo: strconv.Itoa(i), Spot: weakspot.Spot{Kind: weakspot.SlowPage, What: "GET /r/{owner}/{name}/today"}}, 1, 0)
	}
	if len(b.c.people) != maxPeople || len(b.c.counts) != maxCounts {
		t.Errorf("%d people, %d counts", len(b.c.people), len(b.c.counts))
	}
	b.now = b.now.Add(within)
	if b.c.Take(); len(b.c.people) != 0 {
		t.Errorf("%d people are kept past a minute", len(b.c.people))
	}
}

func TestNilCountsNothing(t *testing.T) {
	t.Parallel()
	var c *Counter
	next := http.NewServeMux()
	if c.Handler(next, nil) != http.Handler(next) {
		t.Error("a server that counts nothing wraps its pages")
	}
}

func TestRunSavesWhatIsLeft(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := New(time.Now)
		ctx, stop := context.WithCancel(context.Background())
		var saved atomic.Int32
		done := make(chan struct{})
		go func() { c.Run(ctx, func(_ context.Context, d []Day) { saved.Add(int32(len(d))) }); close(done) }()
		time.Sleep(time.Hour)
		k := Key{Repo: "o/a", Spot: weakspot.Spot{Kind: weakspot.SlowPage, What: "GET /r/{owner}/{name}/today"}}
		c.add(k, 1, 0)
		time.Sleep(Every - time.Second)
		synctest.Wait()
		if saved.Load() != 0 {
			t.Errorf("saved %d before 5 minutes", saved.Load())
		}
		time.Sleep(2 * time.Second)
		synctest.Wait()
		c.add(k, 1, 0)
		stop()
		<-done
		if saved.Load() != 2 {
			t.Errorf("saved %d times, want after 5 minutes and at the end", saved.Load())
		}
	})
}

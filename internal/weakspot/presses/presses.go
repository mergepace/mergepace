// Package presses counts, in memory, two things people meet that no saved
// event says: a form that was refused or sent again and again, and a page
// that was slow (docs/design/weakspots, "People"). What it keeps is a route's
// pattern, never an address, and nothing typed. A person is told apart in
// memory only, for a minute.
package presses

import (
	"context"
	"hash/maphash"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/weakspot"
)

const (
	// Every is how often counts are saved, while there are any.
	Every = 5 * time.Minute
	// Slow is how long a page may take.
	Slow = 2 * time.Second
	// again and within: one person who sends the same form again times
	// within within.
	again  = 3
	within = time.Minute
	// maxCounts and maxPeople bound the memory: past them, a route or a
	// person not seen yet isn't counted.
	maxCounts = 2048
	maxPeople = 4096
)

// Key is one count: a spot in one repository on one day.
type Key struct {
	Repo string
	Day  time.Time
	Spot weakspot.Spot
}

type tally struct {
	weakspot.Tally
	lost time.Duration
}

type sent struct {
	at []time.Time // the presses of the last minute
}

// Counter counts until Take. A nil one counts nothing.
type Counter struct {
	now   func() time.Time
	seed  maphash.Seed
	ready chan struct{}

	mu     sync.Mutex
	counts map[Key]tally
	people map[uint64]*sent
}

// New is an empty Counter on the clock now.
func New(now func() time.Time) *Counter {
	return &Counter{now: now, seed: maphash.MakeSeed(), ready: make(chan struct{}, 1), counts: map[Key]tally{}, people: map[uint64]*sent{}}
}

// Handler counts what next answers. Put it directly around the mux, so the
// route's pattern is set when the answer ends. A browser is told apart by its
// cookies, hashed with a key this process made up: nothing is looked up. A
// request with none has no sign-in, and isn't counted.
func (c *Counter) Handler(next http.Handler) http.Handler {
	if c == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := c.now()
		body := &hashed{ReadCloser: r.Body}
		body.sum.SetSeed(c.seed)
		if r.Method != http.MethodGet && r.Body != nil {
			r.Body = body
		}
		sw := &statusWriter{ResponseWriter: w}
		next.ServeHTTP(sw, r)
		owner, name := r.PathValue("owner"), r.PathValue("name")
		if owner == "" || name == "" || !page(r.Pattern) {
			return
		}
		cookies := r.Header.Get("Cookie")
		if cookies == "" {
			return
		}
		c.answered(owner+"/"+name, r, cookies, body.sum.Sum64(), sw.code(), c.now().Sub(start))
	})
}

// page says whether a route is one a person's browser opens or sends a form
// to: not the API, the connector, a webhook, a file or a live stream.
func page(pattern string) bool {
	_, path, ok := strings.Cut(pattern, " ")
	return ok && strings.HasPrefix(path, "/r/") && !strings.HasSuffix(path, "/changes")
}

func (c *Counter) answered(repo string, r *http.Request, person string, body uint64, code int, took time.Duration) {
	now := c.now()
	add := func(k weakspot.Kind, what string, n int, lost time.Duration) {
		c.add(Key{strings.ToLower(repo), weakspot.Today(now), weakspot.Spot{Kind: k, What: what}}, n, lost)
	}
	if r.Method == http.MethodGet {
		if r.Header.Get("HX-Request") != "" || code >= 300 {
			return // a part of a page, another page, or none
		}
		slow := took > Slow
		add(weakspot.SlowPage, r.Pattern, count(slow), took*time.Duration(count(slow)))
		return
	}
	switch code {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusTooManyRequests:
		return // it says who may do something, and does its job
	}
	for _, refused := range []struct {
		code int
		word string
	}{{400, "400"}, {409, "409"}, {422, "422"}} {
		add(weakspot.PressFailed, r.Pattern+" "+refused.word, count(code == refused.code), 0)
	}
	add(weakspot.PressFailed, r.Pattern+" "+weakspot.Repeated, count(c.repeated(person, r.URL.Path, body, now)), 0)
}

func count(yes bool) int {
	if yes {
		return 1
	}
	return 0
}

// repeated notes a press and says whether it is the 3rd of the same form by
// the same person within a minute: once for each 3.
func (c *Counter) repeated(person, path string, body uint64, now time.Time) bool {
	var h maphash.Hash
	h.SetSeed(c.seed)
	h.WriteString(person + "\n" + path)
	id := h.Sum64() ^ body*0x9e3779b97f4a7c15
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.people[id]
	if s == nil {
		if len(c.people) >= maxPeople {
			c.forget(now)
		}
		if len(c.people) >= maxPeople {
			return false
		}
		s = &sent{}
		c.people[id] = s
	}
	kept := s.at[:0]
	for _, t := range s.at {
		if now.Sub(t) < within {
			kept = append(kept, t)
		}
	}
	if s.at = append(kept, now); len(s.at) < again {
		return false
	}
	s.at = s.at[:0]
	return true
}

// forget drops who pressed nothing for a minute. Hold mu.
func (c *Counter) forget(now time.Time) {
	for id, s := range c.people {
		if len(s.at) == 0 || now.Sub(s.at[len(s.at)-1]) >= within {
			delete(c.people, id)
		}
	}
}

func (c *Counter) add(k Key, n int, lost time.Duration) {
	if !weakspot.Known(k.Spot) {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	t, ok := c.counts[k]
	if !ok && len(c.counts) >= maxCounts {
		return
	}
	t.Count, t.Chances, t.lost = t.Count+n, t.Chances+1, t.lost+lost
	c.counts[k] = t
	select {
	case c.ready <- struct{}{}:
	default:
	}
}

// Day is the counts of one repository on one day.
type Day struct {
	Repo   string
	Day    time.Time
	Counts []weakspot.Count
}

// Take gives what was counted since the last Take, and starts again.
func (c *Counter) Take() []Day {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.forget(c.now())
	by := map[Key]*Day{}
	for k, t := range c.counts {
		at := Key{Repo: k.Repo, Day: k.Day}
		if by[at] == nil {
			by[at] = &Day{Repo: k.Repo, Day: k.Day}
		}
		by[at].Counts = append(by[at].Counts, weakspot.Count{Spot: k.Spot, Tally: t.Tally, Lost: t.lost})
	}
	clear(c.counts)
	out := make([]Day, 0, len(by))
	for _, d := range by {
		out = append(out, *d)
	}
	return out
}

// Run saves what was counted every Every while there is something, until
// ctx ends, and then what is left. What can't be saved is dropped: these are
// counts, and a page never waits for them.
func (c *Counter) Run(ctx context.Context, save func(ctx context.Context, days []Day)) {
	flush := func() {
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if days := c.Take(); len(days) > 0 {
			save(sctx, days)
		}
	}
	defer flush()
	for {
		select {
		case <-ctx.Done():
			return
		case <-c.ready:
		}
		t := time.NewTimer(Every)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
			flush()
		}
	}
}

// hashed is a body that keeps a hash of what was read of it.
type hashed struct {
	io.ReadCloser
	sum maphash.Hash
}

func (h *hashed) Read(p []byte) (int, error) {
	n, err := h.ReadCloser.Read(p)
	h.sum.Write(p[:n])
	return n, err
}

// statusWriter keeps the first status.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 && code >= 200 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) code() int {
	if w.status == 0 {
		return http.StatusOK
	}
	return w.status
}

// Unwrap lets http.ResponseController reach the writer underneath.
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// Flush lets streams keep flushing through the wrapper.
func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

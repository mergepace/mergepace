package web

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/route"
)

// useSource is a git host source that only answers HourUse.
type useSource struct {
	route.Source
	use github.HourUse
}

func (u useSource) HourUse(context.Context, string, string) (github.HourUse, bool) {
	return u.use, true
}

var useReset = time.Date(2026, 11, 6, 13, 0, 0, 0, time.UTC)

// #3138: the admin line sums the hour's calls across server copies, split
// by caller in plain words, most first; it says how many calls GitHub
// counted that no copy made only when there are some.
func TestAPIUseLineByCaller(t *testing.T) {
	t.Parallel()

	line := func(u github.HourUse) string {
		s := &Server{Router: &route.Router{Src: useSource{use: u}}}
		return s.apiUseLine("acme/app")
	}
	use := github.HourUse{Calls: map[string]int{"merge check": 610, "page": 280, "rules page": 20, "dispatcher": 200, "report": 130},
		FromCache: 700, Limit: 5000, Remaining: 3760, Reset: useReset, AllCopies: true}
	want := "GitHub calls this hour: 1,240 of 5,000 (merge checks 610, pages 300, dispatcher 200, report 130; 700 of them answered from the cache) · 3,760 left until 13:00 UTC."
	if got := line(use); got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
	use.Elsewhere = 2162
	if got := line(use); got != want+" GitHub counted 2,162 more calls than Mergepace made: another tool using the same app." {
		t.Fatalf("with calls elsewhere: %q", got)
	}
	// This copy's counts only (no database): it can't tell another copy
	// from another tool.
	use.AllCopies = false
	if got := line(use); !strings.HasSuffix(got, " GitHub counted 2,162 more calls than this server made: another tool using the same app, another copy of this server, or this server before it restarted.") {
		t.Fatalf("this copy only: %q", got)
	}
	// No limit seen yet, nothing from the cache, a caller with no plain name.
	if got := line(github.HourUse{Calls: map[string]int{"webhook": 3, "connector": 1, "new thing": 1}, Remaining: -1}); got != "GitHub calls this hour: 5 (GitHub events 3, agents 1, new thing 1)." {
		t.Fatalf("no limit: %q", got)
	}
	for _, internal := range []string{"merge check ", "rules page", "webhook", "connector"} {
		if strings.Contains(line(github.HourUse{Calls: map[string]int{"merge check": 1, "rules page": 1, "webhook": 1, "connector": 1}, Remaining: -1}), internal) {
			t.Fatalf("an internal name %q is shown", internal)
		}
	}
}

func TestDigits(t *testing.T) {
	t.Parallel()

	for n, want := range map[int]string{0: "0", 999: "999", 1000: "1,000", 1240: "1,240", 1234567: "1,234,567", -5000: "-5,000"} {
		if got := digits(n); got != want {
			t.Errorf("digits(%d) = %q; want %q", n, got, want)
		}
	}
}

// #3182: the API-limit note sits below the Overview's answer card, never
// above it, with its "What to do" link; when the numbers couldn't be read
// at all, the note is shown alone.
func TestHostLimitNoteBelowAnswer(t *testing.T) {
	t.Parallel()

	_, app, _ := mergeSite(t)
	const note = "The limit is used up. Numbers update after the reset; agents keep the tasks they hold."
	top := &overviewCard{Tone: "warn", Title: "2 things need you", Text: "See below."}
	for name, d := range map[string]liveData{
		"read":    {Repo: "acme/app", Limit: note, Top: top},
		"limited": {Repo: "acme/app", Limit: note, Limited: true, Top: top},
	} {
		rec := httptest.NewRecorder()
		app.render(rec, "repo", "live", d)
		body := rec.Body.String()
		at := strings.Index(body, note)
		if at < 0 || strings.Count(body, note) != 1 {
			t.Fatalf("%s: note not shown once\n%s", name, body)
		}
		if !strings.Contains(body[at:], `<a href="/docs/troubleshooting#limit-holds-work">What to do</a>`) {
			t.Errorf("%s: no What to do link after the note\n%s", name, body)
		}
		answer := strings.Index(body, `id="status-title"`)
		switch {
		case name == "read" && (answer < 0 || answer > at):
			t.Errorf("read: the note isn't below the answer card\n%s", body)
		case name == "limited" && answer >= 0:
			t.Errorf("limited: an answer card from numbers that couldn't be read\n%s", body)
		}
	}
}

// pastSource is a git host source that answers HourUse and PastHours with
// fixed counts.
type pastSource struct {
	route.Source
	use   github.HourUse
	known bool
	past  []github.HourCalls
	err   error
}

func (p pastSource) HourUse(context.Context, string, string) (github.HourUse, bool) {
	return p.use, p.known
}

func (p pastSource) PastHours(context.Context, string, string, int) ([]github.HourCalls, error) {
	return p.past, p.err
}

// #3312: the Report's GitHub calls card, from fixed counts: this hour
// against the limit with the reset time, the main callers in plain words
// (the rest summed), the answers from the cache, the busiest hour of the
// last 24 (this one, or a past one with its main caller), and one line
// for each state without counts.
func TestReportCallsText(t *testing.T) {
	t.Parallel()

	callsNow := useReset.Add(-20 * time.Minute)
	use := github.HourUse{Calls: map[string]int{"merge check": 610, "page": 280, "rules page": 20, "dispatcher": 200, "report": 130,
		"webhook": 40, "connector": 30, "digest": 10}, FromCache: 700, Limit: 5000, Remaining: 3760, Reset: useReset, AllCopies: true}
	yesterday := time.Date(2026, 11, 5, 21, 0, 0, 0, time.UTC)
	past := []github.HourCalls{
		{Hour: yesterday, Calls: map[string]int{"merge check": 1500, "page": 600}},
		{Hour: yesterday.Add(time.Hour), Calls: map[string]int{"page": 30}},
	}
	got := strings.Join(reportCallsText(use, true, past, nil, callsNow), "\n")
	want := strings.Join([]string{
		"This hour: 1,320 calls to GitHub, against a limit of 5,000 an hour; 3,760 left until 13:00 UTC.",
		"Main callers: merge checks 610, pages 300, dispatcher 200, report 130, GitHub events 40, everything else 40.",
		"700 of them were answered from the cache, which GitHub doesn't count.",
		"Busiest hour in the last 24 hours: 2,100 calls, from Thu Nov 5, 21:00 UTC, mostly merge checks.",
	}, "\n")
	if got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
	// After the reset GitHub's numbers are an old window's: no "left".
	if got := reportCallsText(use, true, past, nil, useReset.Add(time.Minute))[0]; got != "This hour: 1,320 calls to GitHub, against a limit of 5,000 an hour." {
		t.Fatalf("after the reset: %q", got)
	}
	for _, internal := range []string{"merge check ", "rules page", "webhook", "connector", "installation"} {
		if strings.Contains(got, internal) {
			t.Errorf("an internal name %q is shown: %s", internal, got)
		}
	}

	// This hour is the busiest; no limit seen yet; calls GitHub counted
	// that Mergepace didn't make.
	small := github.HourUse{Calls: map[string]int{"page": 3000}, Remaining: -1, Elsewhere: 12, AllCopies: true}
	if got := reportCallsText(small, true, past, nil, callsNow); len(got) != 4 || got[0] != "This hour: 3,000 calls to GitHub." ||
		got[1] != "Main callers: pages 3,000." || !strings.HasPrefix(got[2], "GitHub counted 12 more calls than Mergepace made") ||
		got[3] != "Busiest hour in the last 24 hours: this one." {
		t.Fatalf("this hour busiest: %q", got)
	}

	// Nothing counted at all: one line saying when it shows.
	none := []string{"No calls to GitHub counted yet this hour. They show here as soon as Mergepace reads this repository; reload the page in a minute."}
	for name, c := range map[string]struct {
		known bool
		err   error
	}{"nothing known": {false, nil}, "no database": {false, github.ErrNoCallStore}, "counted none": {true, nil}} {
		u := github.HourUse{Calls: map[string]int{}, Remaining: -1}
		if got := reportCallsText(u, c.known, nil, c.err, callsNow); strings.Join(got, "\n") != none[0] {
			t.Errorf("%s: %q", name, got)
		}
	}
	// No calls this hour, but some in the last 24.
	if got := reportCallsText(github.HourUse{Remaining: -1}, false, past, nil, callsNow); len(got) != 2 || got[0] != "This hour: 0 calls to GitHub." || !strings.Contains(got[1], "2,100 calls, from Thu Nov 5, 21:00 UTC") {
		t.Fatalf("quiet hour: %q", got)
	}
	// The past hours couldn't be read: said, with what to do; without a
	// database the card's own note says what they need (no line here).
	if got := reportCallsText(small, true, nil, errors.New("database away"), callsNow); got[len(got)-1] != "Couldn't read the last 24 hours this time. Reload the page to try again." {
		t.Fatalf("store away: %q", got)
	}
	if got := reportCallsText(small, true, nil, github.ErrNoCallStore, callsNow); strings.Contains(strings.Join(got, " "), "Busiest") || strings.Contains(strings.Join(got, " "), "Couldn't") {
		t.Fatalf("no database: %q", got)
	}
}

// #3312: the card's source: a source that doesn't count says so in one
// line; one that keeps no past hours (no database) sets the note with its
// How link; with past hours there is no note. No git host: no card.
func TestReportCallsFor(t *testing.T) {
	t.Parallel()

	if v := (&Server{}).reportCallsFor(context.Background(), "acme/app"); v != nil {
		t.Fatalf("no git host: %+v", v)
	}
	plain := &Server{Router: &route.Router{Src: route.Source(nil)}}
	if v := plain.reportCallsFor(context.Background(), "acme/app"); v != nil {
		t.Fatalf("nil source: %+v", v)
	}
	type noCount struct{ route.Source }
	s := &Server{Router: &route.Router{Src: noCount{}}, Now: time.Now}
	if v := s.reportCallsFor(context.Background(), "acme/app"); v == nil || len(v.Lines) != 1 || v.NoDatabase ||
		v.Lines[0] != "Mergepace doesn't count the calls of this connection, so there is nothing to show here." {
		t.Fatalf("not counting: %+v", v)
	}
	use := github.HourUse{Calls: map[string]int{"page": 3}, Remaining: -1}
	s = &Server{Router: &route.Router{Src: useSource{use: use}}, Now: time.Now, DocsBase: "https://docs.example"}
	if v := s.reportCallsFor(context.Background(), "acme/app"); v == nil || !v.NoDatabase || v.HostingDoc != "https://docs.example/hosting.md" {
		t.Fatalf("no past hours kept: %+v", v)
	}
	s.Router.Src = pastSource{use: use, known: true, err: github.ErrNoCallStore}
	if v := s.reportCallsFor(context.Background(), "acme/app"); v == nil || !v.NoDatabase {
		t.Fatalf("no call store: %+v", v)
	}
	s.Router.Src = pastSource{use: use, known: true}
	if v := s.reportCallsFor(context.Background(), "acme/app"); v == nil || v.NoDatabase || v.Lines[len(v.Lines)-1] != "Busiest hour in the last 24 hours: this one." {
		t.Fatalf("with a database: %+v", v)
	}
}

// stallRepoSource is a git host whose reads of a repository wait, while
// stalled, until the test frees them (or their time runs out), and answer
// err; each read says it started on started.
type stallRepoSource struct {
	route.Source
	mu      sync.Mutex
	calls   int
	err     error
	release chan struct{} // nil: reads answer at once
	started chan struct{}
}

func (f *stallRepoSource) DefaultBranch(ctx context.Context, owner, name string) (string, error) {
	f.mu.Lock()
	f.calls++
	rel, err := f.release, f.err
	f.mu.Unlock()
	f.started <- struct{}{}
	if rel != nil {
		select {
		case <-rel:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	return "", err
}

// stall makes the next reads wait until free, and answer err.
func (f *stallRepoSource) stall(err error) {
	f.mu.Lock()
	f.err, f.release = err, make(chan struct{})
	f.mu.Unlock()
}

func (f *stallRepoSource) free() {
	f.mu.Lock()
	if f.release != nil {
		close(f.release)
		f.release = nil
	}
	f.mu.Unlock()
}

func (f *stallRepoSource) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

// waitHostRead waits for the background read of repo that hostNotice
// started, if one runs.
func waitHostRead(s *Server, repo string) {
	s.waitBackground()
}

// #3373: with a git host that doesn't answer, a repository tab never waits
// on it: hostNotice answers from the last read kept (none: no banner) and
// reads in the background, one read at a time; a later load shows what it
// found.
func TestHostNoticeNeverWaits(t *testing.T) {
	t.Parallel()

	var now atomic.Int64 // read by the background reads too
	now.Store(time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC).UnixNano())
	clock := func() time.Time { return time.Unix(0, now.Load()).UTC() }
	src := &stallRepoSource{started: make(chan struct{}, 10)}
	t.Cleanup(src.free)
	s := &Server{Now: clock, Router: &route.Router{Src: src}}
	notice := func() (bool, string) {
		t.Helper()
		unread, banner, limit := s.hostNotice(context.Background(), "acme/app")
		if limit != "" {
			t.Fatalf("limit %q with no limit in force", limit)
		}
		return unread, banner
	}

	// No read kept yet (as after a restart), the git host stalled: no
	// banner, at once, however many loads; one read runs.
	src.stall(&github.Error{Status: 502})
	for i := 0; i < 3; i++ {
		if unread, banner := notice(); unread || banner != "" {
			t.Fatalf("load %d while the first read stalls: %v %q; want nothing", i, unread, banner)
		}
		if i == 0 {
			<-src.started
		}
	}
	if n := src.count(); n != 1 {
		t.Fatalf("%d reads at once; want 1", n)
	}
	src.free()
	waitHostRead(s, "acme/app")
	if _, banner := notice(); banner != "GitHub isn't answering. Mergepace tries again every minute." {
		t.Fatalf("after the read failed: banner %q", banner)
	}
	if n := src.count(); n != 1 {
		t.Fatalf("a fresh read was read again: %d reads", n)
	}

	// The kept read is stale: the next load still answers from it at once,
	// while the git host stalls again; once that read works, no banner.
	now.Add(int64(hostRecheck))
	src.stall(nil)
	if _, banner := notice(); !strings.HasPrefix(banner, "GitHub isn't answering.") {
		t.Fatalf("stale read, git host stalled: banner %q; want the last answer", banner)
	}
	<-src.started
	if _, banner := notice(); !strings.HasPrefix(banner, "GitHub isn't answering.") {
		t.Fatalf("second load while the read stalls: banner %q", banner)
	}
	if n := src.count(); n != 2 {
		t.Fatalf("%d reads; want 2 (one at a time)", n)
	}
	src.free()
	waitHostRead(s, "acme/app")
	if unread, banner := notice(); unread || banner != "" {
		t.Fatalf("after a good read: %v %q; want nothing", unread, banner)
	}

	// The repository can't be read any more: the load after the read says so.
	now.Add(int64(hostRecheck))
	src.stall(&github.Error{Status: 404})
	notice()
	<-src.started
	src.free()
	waitHostRead(s, "acme/app")
	if unread, _ := notice(); !unread {
		t.Fatal("after a refused read: the repository still reads as readable")
	}
}

// #3373: the reads kept are bounded (hostKept): a full list drops the
// entries not being read, and while every entry is being read, a new
// repository starts no read (and isn't kept) until a later load.
func TestHostNoticeReadsBounded(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	src := &stallRepoSource{started: make(chan struct{}, 10)}
	s := &Server{Now: func() time.Time { return now }, Router: &route.Router{Src: src}}
	s.hostSeen = map[string]hostEntry{}
	for i := 0; i < hostKept; i++ {
		s.hostSeen["acme/r"+strconv.Itoa(i)] = hostEntry{reading: make(chan struct{})}
	}
	if unread, banner, _ := s.hostNotice(context.Background(), "acme/app"); unread || banner != "" {
		t.Fatalf("full: %v %q; want nothing", unread, banner)
	}
	if _, ok := s.hostSeen["acme/app"]; ok || len(s.hostSeen) != hostKept {
		t.Fatalf("full of reads: kept the new repository (%d kept)", len(s.hostSeen))
	}
	if n := src.count(); n != 0 {
		t.Fatalf("full of reads: %d reads started; want none", n)
	}
	// One entry is done reading: it makes room, the reads in progress stay.
	s.hostSeen["acme/r0"] = hostEntry{checked: now, okAt: now}
	s.hostNotice(context.Background(), "acme/app")
	<-src.started
	s.mu.Lock()
	_, kept := s.hostSeen["acme/app"]
	_, dropped := s.hostSeen["acme/r0"]
	n := len(s.hostSeen)
	s.mu.Unlock()
	if !kept || dropped || n != hostKept {
		t.Fatalf("room made: new kept %v, done entry kept %v, %d kept", kept, dropped, n)
	}
	waitHostRead(s, "acme/app")
}

// #3121: the card names the endpoints GitHub counted most, at most five.
func TestEndpointsLine(t *testing.T) {
	t.Parallel()
	if got := endpointsLine(nil); got != "" {
		t.Fatalf("no endpoints: %q", got)
	}
	got := endpointsLine(map[string]int{"GET pulls/*": 300, "GET commits/*/check-runs": 1200, "GET pulls/*/files": 40,
		"GET issues/*": 40, "POST check-runs": 7, "GET (repository)": 2})
	want := "Counted by GitHub, most this hour (this copy of Mergepace): GET commits/*/check-runs 1,200, GET pulls/* 300, GET issues/* 40, GET pulls/*/files 40, POST check-runs 7."
	if got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}

// limitTransport answers, while limited is set, every repository read sent
// with the installation's token (none, in these tests) with GitHub's
// used-up limit, and passes the rest on.
type limitTransport struct {
	next    http.RoundTripper
	limited atomic.Bool
}

func (l *limitTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	auth := r.Header.Get("Authorization")
	if strings.HasPrefix(r.URL.Path, "/repos/") && auth == "" && l.limited.Load() {
		h := http.Header{}
		h.Set("X-RateLimit-Limit", "5000")
		h.Set("X-RateLimit-Remaining", "0")
		h.Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
		return &http.Response{StatusCode: http.StatusForbidden, Header: h, Request: r,
			Body: io.NopCloser(strings.NewReader(`{"message":"API rate limit exceeded"}`))}, nil
	}
	return l.next.RoundTrip(r)
}

// #3943: with the installation's limit used up, a signed-in person's
// repository page still loads and its read of the repository is made with
// their own token; the installation's limit still holds merges, and the
// person's read changes no access answer.
func TestPagesReadWithPersonToken(t *testing.T) {
	t.Parallel()

	site, app, _, browser := signedInMergeSite(t)
	lt := &limitTransport{next: app.GitHub.HTTP.Transport}
	if lt.next == nil {
		lt.next = http.DefaultTransport
	}
	app.GitHub.HTTP.Transport = lt
	lt.limited.Store(true)
	if _, err := app.GitHub.GetRepo(context.Background(), "acme", "app"); !errors.As(err, new(*github.RateLimitError)) {
		t.Fatalf("installation read: %v, want its limit", err)
	}
	if code, _ := get(t, browser, site.URL+"/r/acme/app/today"); code != http.StatusOK {
		t.Fatalf("page with the installation's limit used up: %d", code)
	}
	app.waitBackground()
	app.mu.Lock()
	e := app.hostSeen["acme/app"]
	app.mu.Unlock()
	if e.okAt.IsZero() || e.unread || e.slow {
		t.Fatalf("the person's read wasn't kept: %+v", e)
	}
	// Merges and dispatch stay on the installation's limit.
	if err := app.GitHub.Limited("acme", "app"); err == nil {
		t.Fatal("the person's read lifted the installation's limit")
	}
	if u, _ := app.GitHub.HourUse(context.Background(), "acme", "app"); u.People == 0 || u.Calls["page"] != 0 {
		t.Fatalf("HourUse = %+v, want the page's read counted apart, as the person's", u)
	}
	// Access answers don't change.
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	for _, c := range browser.Jar.Cookies(mustURL(t, site.URL)) {
		req.AddCookie(c)
	}
	if ok, err := app.Auth.CanSee(context.Background(), req, "acme/app"); !ok || err != nil {
		t.Fatalf("CanSee = %v %v after the person's read", ok, err)
	}
	if app.Auth.CanWrite(req, "acme/other") {
		t.Fatal("write access widened after the person's read")
	}
}

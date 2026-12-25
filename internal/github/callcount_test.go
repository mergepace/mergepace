package github

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/integration"
)

// memCalls is a CallStore in memory with the database's rules: rows by
// (installation, hour, copy, caller), each write replacing its rows.
type memCalls struct {
	mu   sync.Mutex
	rows map[[2]string]map[time.Time]HourCalls // (installation, copy) → hour → counts
	fail bool
	n    int // saves
}

func (m *memCalls) SaveCalls(_ context.Context, copy string, counts []HourCalls, _ time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail {
		return errors.New("database away")
	}
	m.n++
	if m.rows == nil {
		m.rows = map[[2]string]map[time.Time]HourCalls{}
	}
	for _, h := range counts {
		k := [2]string{h.Installation, copy}
		if m.rows[k] == nil {
			m.rows[k] = map[time.Time]HourCalls{}
		}
		old := m.rows[k][h.Hour]
		calls := map[string]int{}
		for n, v := range old.Calls {
			calls[n] = v
		}
		for n, v := range h.Calls { // an upsert per caller
			calls[n] = v
		}
		h.Calls = calls
		m.rows[k][h.Hour] = h
	}
	return nil
}

func (m *memCalls) HourCalls(_ context.Context, inst string, hour, reset time.Time, except string) (HourCalls, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := HourCalls{Installation: inst, Hour: hour, Calls: map[string]int{}, CachedBy: map[string]int{}}
	if m.fail {
		return out, errors.New("database away")
	}
	for k, hours := range m.rows {
		if k[0] != inst || k[1] == except {
			continue
		}
		h := hours[hour]
		for n, v := range h.Calls {
			out.Calls[n] += v
		}
		out.FromCache += h.FromCache
		for n, v := range h.CachedBy {
			out.CachedBy[n] += v
		}
		w := 0
		for _, h := range hours {
			if !reset.IsZero() && h.WindowReset.Equal(reset) {
				w = max(w, h.WindowCalls)
			}
		}
		out.WindowCalls += w
	}
	return out, nil
}

// safeClock is a settable clock that a goroutine may read.
type safeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *safeClock) now() time.Time  { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *safeClock) set(t time.Time) { c.mu.Lock(); c.t = t; c.mu.Unlock() }

// countServer answers every call with GitHub's window numbers: limit 5000,
// remaining as left says, resetting at reset.
func countServer(t *testing.T, reset time.Time, left func() int) *httptest.Server {
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-RateLimit-Limit", "5000")
		w.Header().Set("X-RateLimit-Remaining", strconv.Itoa(left()))
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
		w.Write([]byte(`{"id":1,"full_name":"acme/app"}`))
	}))
	return srv
}

func countClient(srv *httptest.Server, clk *safeClock, log *slog.Logger) *Client {
	return &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv), Now: clk.now, Log: log,
		RepoToken: func(context.Context, string, string) (string, error) { return "t", nil }}
}

func calls(t *testing.T, c *Client, caller string, n int) {
	t.Helper()
	ctx := integration.WithCaller(context.Background(), caller)
	for i := 0; i < n; i++ {
		if _, err := c.GetRepo(ctx, "acme", "app"); err != nil {
			t.Fatal(err)
		}
	}
}

// #3138: two copies and a restart: the hour's sums survive the restart and
// add up across copies, a repeated save doesn't count twice, and calls no
// copy made are GitHub's alone.
func TestCallCountsAddUpAcrossCopiesAndRestarts(t *testing.T) {
	t.Parallel()

	clk := &safeClock{t: time.Date(2026, 11, 20, 12, 10, 0, 0, time.UTC)}
	reset := time.Date(2026, 11, 20, 12, 50, 0, 0, time.UTC)
	left := 5000
	var mu sync.Mutex
	srv := countServer(t, reset, func() int { mu.Lock(); defer mu.Unlock(); left--; return left })
	db := &memCalls{}
	ctx := context.Background()

	a := countClient(srv, clk, quiet)
	ka := a.KeepCalls(db, "")
	b := countClient(srv, clk, quiet)
	kb := b.KeepCalls(db, "")
	if ka.Copy() == kb.Copy() || ka.Copy() == "" {
		t.Fatalf("copies share an ID: %q %q", ka.Copy(), kb.Copy())
	}
	calls(t, a, "merge check", 6)
	calls(t, a, "page", 2)
	calls(t, b, "merge check", 3)
	calls(t, b, "dispatcher", 4)
	for _, k := range []*CallCounts{ka, kb, ka, kb} { // each saved twice: no double count
		if err := k.Save(ctx); err != nil {
			t.Fatal(err)
		}
	}
	// a stops and starts again: a new copy with fresh counts.
	ka.Stop(ctx)
	a2 := countClient(srv, clk, quiet)
	a2.KeepCalls(db, "")
	calls(t, a2, "merge check", 1)
	// 5 calls by another tool on the same installation.
	mu.Lock()
	left -= 5
	mu.Unlock()
	calls(t, a2, "page", 1)

	u, ok := a2.HourUse(ctx, "acme", "app")
	if !ok || !u.AllCopies {
		t.Fatalf("no use: %+v %v", u, ok)
	}
	want := map[string]int{"merge check": 10, "page": 3, "dispatcher": 4}
	for n, v := range want {
		if u.Calls[n] != v {
			t.Fatalf("calls %v; want %v", u.Calls, want)
		}
	}
	if len(u.Calls) != len(want) {
		t.Fatalf("calls %v; want %v", u.Calls, want)
	}
	if u.Limit != 5000 || u.Remaining != 5000-17-5 || !u.Reset.Equal(reset) {
		t.Fatalf("limit %d, remaining %d, reset %v", u.Limit, u.Remaining, u.Reset)
	}
	if u.Elsewhere != 5 {
		t.Fatalf("elsewhere %d; want the other tool's 5", u.Elsewhere)
	}
	// b sees the same sums, with its own live counts, once a2 saved.
	if err := a2.st.saver.Save(ctx); err != nil {
		t.Fatal(err)
	}
	if u, _ := b.HourUse(ctx, "acme", "app"); u.Calls["merge check"] != 10 || u.Calls["page"] != 3 {
		t.Fatalf("b's sums: %v", u.Calls)
	}

	// The database doesn't answer: this copy's own counts, said so.
	db.mu.Lock()
	db.fail = true
	db.mu.Unlock()
	if u, ok := a2.HourUse(ctx, "acme", "app"); !ok || u.AllCopies || u.Calls["merge check"] != 1 {
		t.Fatalf("with the database away: %+v", u)
	}
}

// Without a CallStore, HourUse is this copy's counts, as before.
func TestHourUseWithoutStore(t *testing.T) {
	t.Parallel()

	clk := &safeClock{t: time.Date(2026, 11, 20, 12, 10, 0, 0, time.UTC)}
	srv := countServer(t, time.Date(2026, 11, 20, 12, 50, 0, 0, time.UTC), func() int { return 4000 })
	c := countClient(srv, clk, quiet)
	if _, ok := c.HourUse(context.Background(), "acme", "app"); ok {
		t.Fatal("use known before any call")
	}
	calls(t, c, "page", 3)
	u, ok := c.HourUse(context.Background(), "acme", "app")
	if !ok || u.AllCopies || u.Calls["page"] != 3 || u.Remaining != 4000 || u.Elsewhere != 997 {
		t.Fatalf("got %+v", u)
	}
}

// Run saves about once a minute, spread, and just after the hour's turn;
// the hour before's last counts are saved even when calls came after the
// turn; a failed save is tried again. A fake clock: no real waits.
func TestCallCountsRunSavesOnTimeAndAtTheTurn(t *testing.T) {
	t.Parallel()

	clk := &safeClock{t: time.Date(2026, 11, 20, 12, 58, 30, 0, time.UTC)}
	srv := countServer(t, time.Date(2026, 11, 20, 13, 30, 0, 0, time.UTC), func() int { return 4000 })
	db := &memCalls{}
	c := countClient(srv, clk, quiet)
	k := c.KeepCalls(db, "copy-1")

	// The waits: a minute spread by up to a quarter either way, never past
	// a little after the turn.
	k.Spread = func(n time.Duration) time.Duration { return n - 1 }
	if d := k.wait(clk.now()); d != 75*time.Second-1 {
		t.Fatalf("wait %v; want just under 75s at the most spread", d)
	}
	k.Spread = func(time.Duration) time.Duration { return 0 }
	if d := k.wait(clk.now()); d != 45*time.Second {
		t.Fatalf("wait %v; want 45s with no spread", d)
	}
	clk.set(time.Date(2026, 11, 20, 12, 59, 40, 0, time.UTC))
	if d := k.wait(clk.now()); d != 21*time.Second {
		t.Fatalf("wait %v; want 21s: just after the turn", d)
	}
	clk.set(time.Date(2026, 11, 20, 12, 58, 30, 0, time.UTC))

	waits := make(chan time.Duration)
	fire := make(chan time.Time)
	k.After = func(d time.Duration) <-chan time.Time { waits <- d; return fire }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); k.Run(ctx) }()
	step := func() {
		t.Helper()
		<-waits
		fire <- time.Time{}
	}
	saved := func(hour int, caller string) int {
		db.mu.Lock()
		defer db.mu.Unlock()
		return db.rows[[2]string{"acme", "copy-1"}][time.Date(2026, 11, 20, hour, 0, 0, 0, time.UTC)].Calls[caller]
	}

	calls(t, c, "page", 2)
	step() // saves 12:00's 2
	<-waits
	if saved(12, "page") != 2 {
		t.Fatalf("12:00 saved %d; want 2", saved(12, "page"))
	}
	// A failed save, then calls on both sides of the turn.
	db.mu.Lock()
	db.fail = true
	db.mu.Unlock()
	calls(t, c, "page", 1)
	fire <- time.Time{}
	<-waits
	clk.set(time.Date(2026, 11, 20, 13, 0, 5, 0, time.UTC))
	calls(t, c, "page", 4)
	db.mu.Lock()
	db.fail = false
	db.mu.Unlock()
	fire <- time.Time{}
	<-waits
	if saved(12, "page") != 3 || saved(13, "page") != 4 {
		t.Fatalf("after the turn: 12:00 %d (want 3), 13:00 %d (want 4)", saved(12, "page"), saved(13, "page"))
	}
	// Nothing changed: nothing written.
	db.mu.Lock()
	n := db.n
	db.mu.Unlock()
	fire <- time.Time{}
	<-waits
	db.mu.Lock()
	if db.n != n {
		t.Fatalf("saved %d times with nothing changed", db.n-n)
	}
	db.mu.Unlock()
	cancel()
	<-done
}

// A copy that stops saves its counts and logs this hour's, by caller, as
// the hourly line does; without a CallStore it still logs them.
func TestCallCountsStopLogs(t *testing.T) {
	t.Parallel()

	clk := &safeClock{t: time.Date(2026, 11, 20, 12, 10, 0, 0, time.UTC)}
	srv := countServer(t, time.Date(2026, 11, 20, 12, 50, 0, 0, time.UTC), func() int { return 4000 })
	for _, keep := range []bool{true, false} {
		var buf strings.Builder
		var mu sync.Mutex
		log := slog.New(slog.NewTextHandler(writerFunc(func(p []byte) (int, error) {
			mu.Lock()
			defer mu.Unlock()
			return buf.Write(p)
		}), nil))
		c := countClient(srv, clk, log)
		db := &memCalls{}
		calls(t, c, "merge check", 3)
		calls(t, c, "page", 1)
		if keep {
			k := c.KeepCalls(db, "copy-1")
			calls(t, c, "page", 1)
			k.Stop(context.Background())
			db.mu.Lock()
			got := db.rows[[2]string{"acme", "copy-1"}][time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)].Calls
			db.mu.Unlock()
			if got["merge check"] != 3 || got["page"] != 2 {
				t.Fatalf("saved at stop: %v", got)
			}
		} else {
			c.LogStopping()
		}
		mu.Lock()
		l := buf.String()
		mu.Unlock()
		if !strings.Contains(l, `msg="github: calls this hour (stopping)"`) || !strings.Contains(l, "installation=acme") ||
			!strings.Contains(l, `by_caller="merge check=3 page=`) {
			t.Fatalf("keep %v: stop log %q", keep, l)
		}
	}
}

// #3312: PastHours sums every copy's saved counts for each full hour
// before this one, oldest first, leaving out the current hour and hours
// with no calls; it reuses its answer for a minute within the hour; it
// says when no CallStore keeps the counts and when the store fails.
func TestPastHours(t *testing.T) {
	t.Parallel()

	clk := &safeClock{t: time.Date(2026, 11, 20, 9, 30, 0, 0, time.UTC)}
	srv := countServer(t, time.Date(2026, 11, 20, 23, 0, 0, 0, time.UTC), func() int { return 4000 })
	db := &memCalls{}
	ctx := context.Background()
	a := countClient(srv, clk, quiet)
	ka := a.KeepCalls(db, "")
	b := countClient(srv, clk, quiet)
	kb := b.KeepCalls(db, "")
	save := func() {
		t.Helper()
		for _, k := range []*CallCounts{ka, kb} {
			if err := k.Save(ctx); err != nil {
				t.Fatal(err)
			}
		}
	}
	calls(t, a, "merge check", 4) // 09:00
	calls(t, b, "page", 2)
	save()
	clk.set(time.Date(2026, 11, 20, 11, 10, 0, 0, time.UTC)) // 10:00 had none
	calls(t, a, "dispatcher", 7)
	save()
	clk.set(time.Date(2026, 11, 20, 12, 5, 0, 0, time.UTC))
	calls(t, b, "page", 1) // this hour: not a past one
	save()

	got, err := a.PastHours(ctx, "acme", "app", PastHoursMax)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || !got[0].Hour.Equal(time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)) || !got[1].Hour.Equal(time.Date(2026, 11, 20, 11, 0, 0, 0, time.UTC)) {
		t.Fatalf("hours %+v; want 09:00 and 11:00", got)
	}
	if got[0].Calls["merge check"] != 4 || got[0].Calls["page"] != 2 || got[1].Calls["dispatcher"] != 7 || len(got[1].Calls) != 1 {
		t.Fatalf("counts %v, %v", got[0].Calls, got[1].Calls)
	}
	// n bounds the hours: the 2 before 12:00 hold 11:00 only.
	if got, err := a.PastHours(ctx, "acme", "app", 2); err != nil || len(got) != 1 || got[0].Calls["dispatcher"] != 7 {
		t.Fatalf("2 hours: %+v %v", got, err)
	}

	// Within a minute the answer is reused: no read, so a store that
	// fails now isn't asked.
	db.mu.Lock()
	db.fail = true
	db.mu.Unlock()
	clk.set(time.Date(2026, 11, 20, 12, 5, 50, 0, time.UTC))
	if got, err := a.PastHours(ctx, "acme", "app", PastHoursMax); err != nil || len(got) != 2 {
		t.Fatalf("reused: %+v %v", got, err)
	}
	// After it, the store is read again, and its failure is said.
	clk.set(time.Date(2026, 11, 20, 12, 6, 10, 0, time.UTC))
	if _, err := a.PastHours(ctx, "acme", "app", PastHoursMax); err == nil || errors.Is(err, ErrNoCallStore) {
		t.Fatalf("store away: %v", err)
	}

	// Without a CallStore: nothing past is known, and that's said.
	c := countClient(srv, clk, quiet)
	calls(t, c, "page", 1)
	if _, err := c.PastHours(ctx, "acme", "app", PastHoursMax); !errors.Is(err, ErrNoCallStore) {
		t.Fatalf("no store: %v", err)
	}
}

// #3763: Used is GitHub's count for its window, and only while the window
// lasts and GitHub's numbers are known.
func TestHourUseUsed(t *testing.T) {
	t.Parallel()
	reset := time.Date(2026, 11, 22, 17, 0, 0, 0, time.UTC)
	now := reset.Add(-time.Minute)
	for _, c := range []struct {
		name string
		u    HourUse
		now  time.Time
		used int
		ok   bool
	}{
		{"known", HourUse{Limit: 5000, Remaining: 1480, Reset: reset}, now, 3520, true},
		{"none yet", HourUse{Limit: 5000, Remaining: -1, Reset: reset}, now, 0, false},
		{"no limit", HourUse{Remaining: 10, Reset: reset}, now, 0, false},
		{"no reset", HourUse{Limit: 5000, Remaining: 10}, now, 0, false},
		{"window over", HourUse{Limit: 5000, Remaining: 10, Reset: reset}, reset, 0, false},
		{"more left than the limit", HourUse{Limit: 5000, Remaining: 6000, Reset: reset}, now, 0, true},
	} {
		used, ok := c.u.Used(c.now)
		if used != c.used || ok != c.ok {
			t.Errorf("%s: %d, %v", c.name, used, ok)
		}
	}
}

// #4244: the people's calls on an owner's repositories add up over every
// server copy's saved counts, saved by owner and never by person.
func TestPeopleCallsAddUpAcrossCopies(t *testing.T) {
	t.Parallel()

	clk := &safeClock{t: time.Date(2026, 11, 25, 12, 10, 0, 0, time.UTC)}
	srv := countServer(t, time.Date(2026, 11, 25, 12, 50, 0, 0, time.UTC), func() int { return 4000 })
	db := &memCalls{}
	ctx := context.Background()
	a, b := countClient(srv, clk, quiet), countClient(srv, clk, quiet)
	ka, kb := a.KeepCalls(db, ""), b.KeepCalls(db, "")
	read := func(c *Client, login string, n int) {
		as := c.AsPerson(ctx, login, "ghu_"+login)
		for i := 0; i < n; i++ {
			if _, err := c.GetRepo(as, "acme", "app"); err != nil {
				t.Fatal(err)
			}
		}
	}
	read(a, "ann", 2)
	read(a, "bob", 1)
	read(b, "cy", 3)
	for _, k := range []*CallCounts{ka, kb, ka} { // a repeated save counts nothing twice
		if err := k.Save(ctx); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []*Client{a, b} {
		u, ok := c.HourUse(ctx, "acme", "app")
		if !ok || u.People != 6 {
			t.Fatalf("HourUse.People = %d (ok %v), want every copy's 6", u.People, ok)
		}
	}
	if u, _ := a.HourUse(ctx, "other", "app"); u.People != 0 {
		t.Fatalf("another owner's People = %d, want 0", u.People)
	}
	db.mu.Lock()
	defer db.mu.Unlock()
	for k := range db.rows {
		if strings.Contains(k[0], "ann") || strings.Contains(k[0], "cy") || strings.Contains(k[0], "bob") {
			t.Fatalf("a person's name was saved: %q", k[0])
		}
	}
}

// LimitUse is the limit's numbers alone, from memory: the saved counts
// aren't read.
func TestLimitUseReadsNoDatabase(t *testing.T) {
	t.Parallel()

	reset := time.Date(2026, 11, 20, 12, 50, 0, 0, time.UTC)
	clk := &safeClock{t: time.Date(2026, 11, 20, 12, 10, 0, 0, time.UTC)}
	c := countClient(countServer(t, reset, func() int { return 1000 }), clk, quiet)
	c.KeepCalls(noCallReads{t: t}, "")
	if _, ok := c.LimitUse("acme", "app"); ok {
		t.Fatal("a limit known before any call")
	}
	calls(t, c, "page", 1)
	u, ok := c.LimitUse("acme", "app")
	if used, known := u.Used(clk.now()); !ok || !known || used != 4000 || u.Limit != 5000 || !u.Reset.Equal(reset) {
		t.Fatalf("got %+v %v", u, ok)
	}
}

// noCallReads is a CallStore nobody may read the hour's calls from.
type noCallReads struct {
	CallStore
	t *testing.T
}

func (n noCallReads) HourCalls(context.Context, string, time.Time, time.Time, string) (HourCalls, error) {
	n.t.Error("the saved counts were read")
	return HourCalls{}, nil
}

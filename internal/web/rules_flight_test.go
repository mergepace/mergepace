package web

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// #3926, #4200: a finished build is kept for rulesFlightKeep and handed to
// every load in that time (the next visit, not only the page's refresh); a
// refresh while it runs joins it; a dropped one is never handed over.
func TestRulesFlightSetKeepsFinishedBuild(t *testing.T) {
	t.Parallel()

	var set rulesFlightSet
	now := time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)
	fl, start, full := set.join("acme/app|1||", now)
	if !start || full {
		t.Fatalf("first join: start %v full %v", start, full)
	}
	if again, start, _ := set.join("acme/app|1||", now); again != fl || start {
		t.Fatal("a load while the build runs started another")
	}
	if other, start, _ := set.join("acme/app|2||", now); other == fl || !start {
		t.Fatal("another viewer shared the build")
	}
	fl.status = http.StatusOK
	set.finish("acme/app|1||", fl, now)
	for _, d := range []time.Duration{time.Second, 30 * time.Second, rulesFlightKeep - time.Second} {
		if got, start, _ := set.join("acme/app|1||", now.Add(d)); got != fl || start {
			t.Fatalf("a visit %v after the build didn't get it", d)
		}
	}
	if got, start, _ := set.join("acme/app|1||", now.Add(rulesFlightKeep)); got == fl || !start {
		t.Fatal("an answer kept past rulesFlightKeep was handed over")
	}
}

// A drop forgets the builds of that repository (and an owner's, with a
// slash), running or finished, and no other.
func TestRulesFlightSetDrop(t *testing.T) {
	t.Parallel()

	var set rulesFlightSet
	now := time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)
	keys := []string{"acme/app|1||", "acme/app|2||", "acme/other|1||", "acme/app2|1||", "zed/app|1||"}
	fls := map[string]*rulesFlight{}
	for _, k := range keys {
		fl, _, _ := set.join(k, now)
		fl.status = http.StatusOK
		fls[k] = fl
	}
	set.finish("acme/app|1||", fls["acme/app|1||"], now) // the others still run
	set.drop("Acme/App")
	for _, k := range keys {
		got, start, _ := set.join(k, now)
		dropped := strings.HasPrefix(k, "acme/app|")
		if dropped != (got != fls[k] && start) {
			t.Errorf("%s: dropped %v, got the same %v, start %v", k, dropped, got == fls[k], start)
		}
		set.finish(k, got, now)
	}
	set.drop("acme/")
	for _, k := range keys[:4] {
		if _, start, _ := set.join(k, now); !start {
			t.Errorf("%s survived a drop of its owner", k)
		}
	}
	if _, start, _ := set.join("zed/app|1||", now); start {
		t.Error("another owner's build was dropped")
	}
}

// A running build that is dropped (a save came meanwhile) isn't kept when
// it finishes, and an error page is never kept.
func TestRulesFlightSetKeepsNothingStale(t *testing.T) {
	t.Parallel()

	var set rulesFlightSet
	now := time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)
	old, _, _ := set.join("acme/app|1||", now)
	set.drop("acme/app")
	old.status = http.StatusOK
	set.finish("acme/app|1||", old, now)
	if got, start, _ := set.join("acme/app|1||", now); got == old || !start {
		t.Fatal("a build dropped while it ran was handed over after it finished")
	}
	if set.running != 1 {
		t.Fatalf("running %d, want 1 (the new build)", set.running)
	}
	bad, _, _ := set.join("acme/app|2||", now)
	bad.status = http.StatusInternalServerError
	set.finish("acme/app|2||", bad, now)
	if got, start, _ := set.join("acme/app|2||", now); got == bad || !start {
		t.Fatal("an error page was kept")
	}
}

// At most rulesFlightRunMax builds run at once: past it nothing starts.
func TestRulesFlightSetCapsRunning(t *testing.T) {
	t.Parallel()

	var set rulesFlightSet
	now := time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)
	var first *rulesFlight
	for i := 0; i < rulesFlightRunMax; i++ {
		fl, start, full := set.join("k"+strconv.Itoa(i), now)
		if !start || full {
			t.Fatalf("build %d: start %v full %v", i, start, full)
		}
		if i == 0 {
			first = fl
		}
	}
	if fl, start, full := set.join("extra", now); fl != nil || start || !full {
		t.Fatalf("past the cap: %v %v %v", fl, start, full)
	}
	first.status = http.StatusOK
	set.finish("k0", first, now)
	if _, start, full := set.join("extra", now); !start || full {
		t.Fatal("a finished build didn't free a place")
	}
}

// The saved-rules page asks again by itself at once (one request that waits
// for the build, no ladder of delays), a few times, then says to reload.
func TestRulesReadingAsksAtOnce(t *testing.T) {
	t.Parallel()

	_, app, _, _ := signedInMergeSite(t)
	for n := 0; n <= rulesRefreshMax; n++ {
		rec := httptest.NewRecorder()
		app.rulesReading(rec, httptest.NewRequest(http.MethodGet, "/r/acme/app/rules", nil), "acme/app", n)
		b := rec.Body.String()
		if strings.Contains(mainOf(b), "delay:") {
			t.Fatalf("refresh %d waits a fixed delay:\n%s", n, b)
		}
		if n == rulesRefreshMax {
			if strings.Contains(mainOf(b), "hx-trigger") || !strings.Contains(b, "Reload this page") {
				t.Fatalf("last refresh:\n%s", b)
			}
			break
		}
		want := `hx-get="/r/acme/app/rules?refreshed=` + itoa(n+1) + `" hx-trigger="load"`
		if !strings.Contains(b, want) {
			t.Fatalf("refresh %d lacks %q", n, want)
		}
	}
}

// The prod bug: each refresh started a new build and none was ever served.
// Now loads while one runs join it, and the refresh after it finishes
// gets its answer without building again.
func TestRulesRefreshGetsFinishedBuild(t *testing.T) {
	t.Parallel()

	srv, app, _, c := signedInMergeSite(t)
	app.rulesFlights.keep = 0 // keep builds, as a server does
	app.rulesWait = noWait
	var clock atomic.Int64 // fake clock, in seconds
	clock.Store(time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC).Unix())
	app.Now = func() time.Time { return time.Unix(clock.Load(), 0) }
	inner := app.GitHub.HTTP.Transport
	if inner == nil {
		inner = http.DefaultTransport
	}
	host := &heldHost{inner: inner, release: make(chan struct{}), armed: make(chan struct{})}
	app.GitHub.HTTP.Transport = host
	if code, _ := get(t, c, srv.URL+"/r/acme/app/agents"); code != http.StatusOK {
		t.Fatalf("warming: %d", code)
	}
	app.forgetRequire("acme/app")
	forgetKeptAccess(app)
	close(host.armed)

	refresh := func(n int) string {
		req, _ := http.NewRequest(http.MethodGet, srv.URL+"/r/acme/app/rules?refreshed="+itoa(n), nil)
		req.Header.Set("HX-Request", "true")
		req.Header.Set("HX-Target", rulesBodyID)
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		sb := new(strings.Builder)
		_, _ = bufCopy(sb, resp)
		return sb.String()
	}
	var wg sync.WaitGroup
	for n := 1; n <= 3; n++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			if b := refresh(n); !strings.Contains(b, "Updating the rest from") {
				t.Errorf("refresh %d while held:\n%s", n, b)
			}
		}(n)
	}
	wg.Wait()
	app.rulesFlights.mu.Lock()
	running := app.rulesFlights.running
	var fl *rulesFlight
	for k, f := range app.rulesFlights.m {
		if strings.Contains(k, rulesBodyID) {
			fl = f
		}
	}
	app.rulesFlights.mu.Unlock()
	if running != 1 || fl == nil {
		t.Fatalf("%d builds running for three refreshes, want one", running)
	}

	close(host.release)
	<-fl.done
	clock.Add(4) // the next refresh comes a few seconds later
	b := refresh(4)
	if strings.Contains(b, "Updating the rest from") || !strings.Contains(b, "Merge rules") {
		t.Fatalf("refresh after the build didn't show the rules:\n%s", b)
	}
	app.rulesFlights.mu.Lock()
	defer app.rulesFlights.mu.Unlock()
	if app.rulesFlights.running != 0 {
		t.Fatal("the refresh started another build")
	}
}

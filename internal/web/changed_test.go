package web

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
)

func TestChangeHubWakesOneRepoOnceAndIsBounded(t *testing.T) {
	t.Parallel()
	var h changeHub
	a, endA, ok := h.subscribe("Acme/App")
	if !ok {
		t.Fatal("subscribe refused")
	}
	b, endB, _ := h.subscribe("acme/other")
	// A burst makes one wake-up; another repository hears nothing.
	h.notify("acme/app")
	h.notify("acme/app")
	h.notify("acme/app")
	if len(a) != 1 || len(b) != 0 {
		t.Fatalf("wake-ups: app %d (want 1), other %d (want 0)", len(a), len(b))
	}
	endA()
	endA() // ending twice changes nothing
	endB()
	if h.total != 0 || len(h.subs) != 0 {
		t.Fatalf("after ending: total %d, repos %d", h.total, len(h.subs))
	}
	for i := 0; i < changesPerRepo; i++ {
		if _, _, ok := h.subscribe("acme/app"); !ok {
			t.Fatalf("stream %d refused under the cap", i)
		}
	}
	if _, _, ok := h.subscribe("acme/app"); ok {
		t.Fatal("a stream over the per-repository cap was taken")
	}
}

func TestEventChangedSkipsStatsOnlyKinds(t *testing.T) {
	t.Parallel()
	s := overviewServer(t)
	ch, end, _ := s.changes.subscribe("acme/app")
	defer end()
	s.eventChanged(events.Event{Repo: "acme/app", Kind: events.PRPhase})
	s.eventChanged(events.Event{Kind: events.ClaimGranted})
	if len(ch) != 0 {
		t.Fatal("a stats-only or repository-less event woke a page")
	}
	s.eventChanged(events.Event{Repo: "acme/app", Kind: events.ClaimGranted})
	if len(ch) != 1 {
		t.Fatal("a claim didn't wake the page")
	}
}

// A recorded event reaches the open stream, and the stream says only
// "changed".
func TestChangesStreamSaysChanged(t *testing.T) {
	t.Parallel()
	app, srv := boardServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/r/acme/app/changes", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("Content-Type %q", ct)
	}
	rd := bufio.NewReader(resp.Body)
	if line, _ := rd.ReadString('\n'); !strings.HasPrefix(line, "retry:") {
		t.Fatalf("first line %q", line)
	}
	rd.ReadString('\n')
	// The stream is open (its headers came back), so the event finds it.
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.ClaimGranted, Agent: "builder-1"})
	for {
		line, err := rd.ReadString('\n')
		if err != nil {
			t.Fatalf("stream ended before a change: %v", err)
		}
		if strings.HasPrefix(line, "event: changed") {
			return
		}
	}
}

// The Overview asks again only when told, and every minute as a backstop;
// a hidden tab's rules are in app.js.
func TestOverviewLivePartListensForChanges(t *testing.T) {
	t.Parallel()
	_, srv := boardServer(t)
	_, body := get(t, noFollow(), srv.URL+"/r/acme/app/today")
	for _, want := range []string{`hx-trigger="load, every 60s, mp:visible, mp:changed"`, `data-changes="/r/acme/app/changes"`} {
		if !strings.Contains(body, want) {
			t.Errorf("the Overview lacks %s", want)
		}
	}
}

// With pages listening, a burst of events makes at most one read of the
// cards per liveCoalesce, and the streams hear only once the new cards
// are kept, so every open tab gets them without a read of its own. The
// clock and the timer are fake.
func TestLiveCoalescesReadsForOpenStreams(t *testing.T) {
	t.Parallel()
	app, _ := boardServer(t)
	now := time.Now()
	app.Now = func() time.Time { return now }
	var due []func()
	var waits []time.Duration
	app.live.After = func(d time.Duration, f func()) { waits, due = append(waits, d), append(due, f) }
	reads := func() int {
		app.live.WG.Wait()
		app.live.Mu.Lock()
		defer app.live.Mu.Unlock()
		return app.live.Reads
	}
	tabA, endA, _ := app.changes.subscribe("acme/app")
	defer endA()
	tabB, endB, _ := app.changes.subscribe("acme/app")
	defer endB()

	app.livePeek("acme/app")
	if n := reads(); n != 1 {
		t.Fatalf("first view: %d reads, want 1", n)
	}
	// A burst right after the read: no read yet, one due, no tab told.
	for i := 0; i < 5; i++ {
		app.eventChanged(events.Event{Repo: "acme/app", Kind: events.ClaimGranted})
	}
	app.livePeek("acme/app") // a tab's backstop poll starts nothing either
	if n := reads(); n != 1 || len(due) != 1 || waits[0] != liveCoalesce {
		t.Fatalf("after a burst: %d reads (want 1), %d due (want 1), wait %v", n, len(due), waits)
	}
	if len(tabA)+len(tabB) != 0 {
		t.Fatal("a tab was told before the new cards were read")
	}
	// The due read runs once, and both tabs hear of it.
	now = now.Add(liveCoalesce)
	due[0]()
	if n := reads(); n != 2 {
		t.Fatalf("after the wait: %d reads, want 2", n)
	}
	if len(tabA) != 1 || len(tabB) != 1 {
		t.Fatalf("tabs told: %d and %d, want 1 each", len(tabA), len(tabB))
	}
	<-tabA
	<-tabB
	// The tabs ask again: the new cards are kept, nothing is read.
	app.livePeek("acme/app")
	app.livePeek("acme/app")
	if n := reads(); n != 2 {
		t.Fatalf("tabs asking after the read: %d reads, want 2", n)
	}
	// An event long after the last read reads at once.
	now = now.Add(liveCoalesce + time.Second)
	app.eventChanged(events.Event{Repo: "acme/app", Kind: events.ClaimGranted})
	if n := reads(); n != 3 || len(due) != 1 {
		t.Fatalf("a later event: %d reads (want 3), %d due (want 1)", n, len(due))
	}
	if len(tabA) != 1 {
		t.Fatal("the tab wasn't told after the later read")
	}
}

// A stream ends by itself at changesMaxAge, under the host's 300 s request
// limit, so the page reconnects instead of being cut. The timer is fake.
func TestChangesStreamEndsBeforeHostLimit(t *testing.T) {
	t.Parallel()
	if changesMaxAge >= 300*time.Second-30*time.Second {
		t.Fatalf("changesMaxAge %v is too close to the 300 s request limit", changesMaxAge)
	}
	app, srv := boardServer(t)
	end := make(chan time.Time)
	asked := make(chan time.Duration, 1)
	app.changes.endAfter = func(d time.Duration) <-chan time.Time { asked <- d; return end }
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/r/acme/app/changes", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if d := <-asked; d != changesMaxAge {
		t.Fatalf("stream timer %v, want %v", d, changesMaxAge)
	}
	close(end)
	if _, err := io.ReadAll(resp.Body); err != nil {
		t.Fatalf("the stream didn't end cleanly: %v", err)
	}
}

// After a page swaps in without a reload, the stream follows the page's
// data-changes: another repository's or none closes the old one.
func TestAppJSStreamFollowsThePage(t *testing.T) {
	t.Parallel()
	js, err := os.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`if (source && sourceURL === url) return;`, `document.addEventListener("htmx:afterSettle", open);`} {
		if !strings.Contains(string(js), want) {
			t.Errorf("app.js lacks %q", want)
		}
	}
}

// A change that comes while the tab is hidden is kept, and asked for when
// the tab is shown again (#769; e2e/refresh.mjs shows it in a browser).
func TestAppJSKeepsAChangeMissedWhileHidden(t *testing.T) {
	t.Parallel()
	js, err := os.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(js), `if (document.hidden) { missed = true; return; }`); n != 2 {
		t.Errorf("app.js keeps a missed change in %d places, want 2: when it comes, and when its wait ends", n)
	}
	if !strings.Contains(string(js), "} else if (missed) {\n      changed();") {
		t.Error("app.js doesn't ask for a missed change when the tab is shown again")
	}
}

// After a webhook the cards are made at once on the router's last snapshot
// (route.ShowLast) while its fresh read runs behind; once that read is in,
// the cards are read again and the open tabs hear of them. The clock and
// the timer are fake.
func TestLiveShowsLastCardsThenTellsTabsWhenRebuilt(t *testing.T) {
	t.Parallel()
	app, _ := boardServer(t)
	now := time.Now()
	app.Now = func() time.Time { return now }
	var mu sync.Mutex
	var due []func()
	app.live.After = func(_ time.Duration, f func()) { mu.Lock(); due = append(due, f); mu.Unlock() }
	settle := func() int {
		app.live.WG.Wait()
		app.Router.WaitReads()
		app.live.WG.Wait()
		app.live.Mu.Lock()
		defer app.live.Mu.Unlock()
		return app.live.Reads
	}
	tab, end, _ := app.changes.subscribe("acme/app")
	defer end()
	app.livePeek("acme/app")
	if n := settle(); n != 1 {
		t.Fatalf("first view: %d reads, want 1", n)
	}

	now = now.Add(liveCoalesce + time.Second)
	app.Router.Invalidate("acme/app") // a webhook
	app.eventChanged(events.Event{Repo: "acme/app", Kind: events.ClaimGranted})
	if n := settle(); n != 2 || len(tab) != 1 {
		t.Fatalf("after the webhook: %d card reads (want 2), tab told %d times (want 1)", n, len(tab))
	}
	<-tab
	mu.Lock()
	got := len(due)
	mu.Unlock()
	if got != 1 {
		t.Fatalf("%d card reads due once the router's read was in, want 1", got)
	}
	now = now.Add(liveCoalesce)
	due[0]()
	if n := settle(); n != 3 || len(tab) != 1 {
		t.Fatalf("after the router's read: %d card reads (want 3), tab told %d times (want 1)", n, len(tab))
	}
}

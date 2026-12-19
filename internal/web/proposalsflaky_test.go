package web

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/levels"
)

const flakyOfferTitle = "Main failed 2 times on tests that passed again. Re-run once before starting a fixer?"

// flakyReds records n red-then-green episodes on main, the newest one
// ending hoursAgo before now, each a day apart, with no merge in them.
func flakyReds(app *Server, now time.Time, n int, hoursAgo int) {
	for i := range n {
		end := now.Add(-time.Duration(hoursAgo+24*i) * time.Hour)
		app.Events.Add(events.Event{At: end.Add(-time.Hour), Repo: "acme/app", Kind: events.MainRed, Detail: "abc123abc123"})
		app.Events.Add(events.Event{At: end, Repo: "acme/app", Kind: events.MainGreen, Detail: "abc123abc123"})
	}
}

// Two main reds in 7 days that passed again with no code change give one
// item, once; Turn on saves the setting at the repository's level and the
// item goes; with the setting on, no item comes back.
func TestFlakyMainOfferTurnOn(t *testing.T) {
	t.Parallel()
	app, press, live, _, fl := proposalsSite(t, "admin")
	now := time.Now()
	flakyReds(app, now, 2, 3)
	out := live()
	if strings.Count(out, flakyOfferTitle) != 1 || !strings.Contains(out, "Turn on") || !strings.Contains(out, "Skip") {
		t.Fatalf("no one item with Turn on and Skip:\n%s", out)
	}
	if strings.Count(live(), flakyOfferTitle) != 1 {
		t.Fatal("the item came twice")
	}
	id := regexp.MustCompile(`/proposals/(\d+)/apply`).FindStringSubmatch(out)
	if id == nil {
		t.Fatalf("no apply form:\n%s", out)
	}
	path := "/r/acme/app/proposals/" + id[1] + "/apply"
	code, body := press(path, nil)
	if code == http.StatusOK && strings.Contains(body, "Looser") {
		// Turning it on writes to the repository's CI: confirm what
		// gets looser first, as for any looser change.
		key := regexp.MustCompile(`name="confirm" value="([^"]*)"`).FindStringSubmatch(body)
		if key == nil {
			t.Fatalf("no confirmation:\n%s", body)
		}
		code, body = press(path, url.Values{"confirm": {key[1]}})
	}
	if code != http.StatusOK || !strings.Contains(body, "Saved") {
		t.Fatalf("turn on answered %d:\n%s", code, body)
	}
	if got := settingSaves(fl, levels.RerunFailedOnMain); len(got) != 1 || got[0] != true {
		t.Fatalf("saved %v, want one true", got)
	}
	if strings.Contains(live(), flakyOfferTitle) {
		t.Fatal("the item stayed after Turn on")
	}
	flakyReds(app, now, 3, 1)
	if strings.Contains(live(), flakyOfferTitle) || strings.Contains(live(), "Re-run once before starting a fixer?") {
		t.Fatal("an item came with the setting already on")
	}
}

// Skip hides it for 30 days; one red, old reds and reds a merge fixed give
// no item.
func TestFlakyMainOfferSkipAndLimits(t *testing.T) {
	t.Parallel()
	app, press, live, _, _ := proposalsSite(t, "admin")
	now := time.Now()
	var mu sync.Mutex
	kept := now
	app.Proposals.Now = func() time.Time { mu.Lock(); defer mu.Unlock(); return kept }
	flakyReds(app, now, 1, 3)
	if strings.Contains(live(), "Re-run once before starting a fixer?") {
		t.Fatal("one flaky red gave an item")
	}
	// A second red that a merge fixed doesn't count.
	app.Events.Add(events.Event{At: now.Add(-50 * time.Hour), Repo: "acme/app", Kind: events.MainRed, Detail: "def456def456"})
	app.Events.Add(events.Event{At: now.Add(-49 * time.Hour), Repo: "acme/app", Kind: events.PRMerged, PR: 9})
	app.Events.Add(events.Event{At: now.Add(-48 * time.Hour), Repo: "acme/app", Kind: events.MainGreen, Detail: "def456def456"})
	if strings.Contains(live(), "Re-run once before starting a fixer?") {
		t.Fatal("a red a merge fixed counted")
	}
	// A second flaky red, 8 days old, is outside the 7 days.
	flakyReds(app, now, 1, 8*24)
	if strings.Contains(live(), "Re-run once before starting a fixer?") {
		t.Fatal("an old red counted")
	}
	flakyReds(app, now, 2, 30)
	out := live()
	id := regexp.MustCompile(`/proposals/(\d+)/skip`).FindStringSubmatch(out)
	if id == nil {
		t.Fatalf("no item:\n%s", out)
	}
	if code, _ := press("/r/acme/app/proposals/"+id[1]+"/skip", nil); code != http.StatusOK {
		t.Fatalf("skip answered %d", code)
	}
	// The offer is made again with the reds still in the last 7 days, and
	// kept away while the skip lasts.
	flakyReds(app, now, 2, 1)
	mu.Lock()
	kept = now.Add(29 * 24 * time.Hour)
	mu.Unlock()
	if strings.Contains(live(), "Re-run once before starting a fixer?") {
		t.Fatal("the item came back inside 30 days")
	}
}

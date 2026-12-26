package web

import (
	"context"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/stuck"
)

// sinceVisits is a last-visit store answering last, recording the calls.
type sinceVisits struct {
	mu     sync.Mutex
	last   time.Time
	repo   string
	person int64
	gap    time.Duration
	calls  int
}

func (v *sinceVisits) LastVisit(_ context.Context, repo string, person int64, _ time.Time, gap time.Duration) (time.Time, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.repo, v.person, v.gap = repo, person, gap
	v.calls++
	return v.last, nil
}

func (v *sinceVisits) seen() (string, int64, time.Duration, int) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.repo, v.person, v.gap, v.calls
}

// sinceRecent and sinceHist are the Recent changes fakes with last visits.
type sinceRecent struct {
	*recentLevels
	*sinceVisits
}

type sinceHist struct {
	recentHist
	*sinceVisits
}

// sinceSection is Today's "Since you were last here" section, "" when the
// page has none.
func sinceSection(page string) string {
	i := strings.Index(page, `<section class="card" id="since-last"`)
	if i < 0 {
		return ""
	}
	s := page[i:]
	return s[:strings.Index(s, "</section>")]
}

// The section lists the changes since the person's last visit, newest
// first, at most 10, with "and N more" linking to Rules › Recent changes;
// a change from before the visit isn't listed. The visit is kept for the
// signed-in person and the repository. A refresh of the live part keeps
// the section shown (hx-preserve) rather than drawing it again (#3273).
func TestSinceLastList(t *testing.T) {
	t.Parallel()
	last := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	rl := &recentLevels{}
	for i := 12; i >= 1; i-- {
		rl.list = append(rl.list, store.RecentChange{Setting: levels.MaxPerHour, Version: int64(i), By: store.Who{ID: "1", Login: "alice"},
			At: last.Add(time.Duration(i) * time.Minute), Before: i, After: i + 1})
	}
	rl.list = append(rl.list, store.RecentChange{Setting: levels.Label, By: store.Who{ID: "2", Login: "bob"}, At: last.Add(-time.Minute), Before: nil, After: "ready"})
	visits := &sinceVisits{last: last}
	site, c := sinceSite(t, rl, visits)
	code, page := get(t, c, site+"/r/acme/app/today")
	if code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	sec := sinceSection(page)
	if sec == "" {
		t.Fatalf("no section:\n%s", page)
	}
	want := []string{`Since you were last here (<time datetime="2026-11-20T09:00:00Z">`}
	for i := 12; i >= 3; i-- {
		want = append(want, fmt.Sprintf("Merges per hour: %d → %d", i, i+1), "alice · ")
	}
	want = append(want, `<a href="/settings?repo=acme/app&amp;open=changes">And 2 more in Settings › What changed here</a>`)
	inOrder(t, sec, want...)
	if strings.Contains(sec, "Merges per hour: 2 → 3") || strings.Contains(sec, "bob") {
		t.Errorf("listed more than 10, or a change from before the visit:\n%s", sec)
	}
	if strings.Contains(sec, "<form") || strings.Contains(sec, "ask first") {
		t.Errorf("Undo on changes that aren't their setting's version now:\n%s", sec)
	}
	repo, person, gap, calls := visits.seen()
	if repo != "acme/app" || person <= 0 || gap != sinceGap || calls != 1 {
		t.Errorf("visit kept for %q, person %d, gap %v, %d calls", repo, person, gap, calls)
	}

	// A refresh of the live part leaves the section, which sits outside it,
	// alone, and isn't a visit.
	_, live := get(t, c, site+"/r/acme/app/live")
	if strings.Contains(live, "since-last") {
		t.Errorf("live part:\n%s", live)
	}
	if _, _, _, n := visits.seen(); n != 1 {
		t.Errorf("a refresh counted as a visit: %d calls", n)
	}

	// With the live cards drawn with the page (the last ones computed),
	// the section is drawn under Needs you, once.
	_, page = get(t, c, site+"/r/acme/app/today")
	if i, j := strings.Index(page, `id="waiting"`), strings.Index(page, `<section class="card" id="since-last"`); i < 0 || j < i || strings.Count(page, `id="since-last"`) != 1 {
		t.Errorf("with the cards, the section isn't once under Needs you:\n%s", page)
	}
}

// sinceSite is a site with sign-in whose levels list rl's changes and
// answer last visits from visits; c is a signed-in admin's browser.
func sinceSite(t *testing.T, rl *recentLevels, visits *sinceVisits) (site string, c *http.Client) {
	t.Helper()
	site, _, c = sinceSiteApp(t, rl, visits)
	return site, c
}

func sinceSiteApp(t *testing.T, rl *recentLevels, visits *sinceVisits) (site string, app *Server, c *http.Client) {
	t.Helper()
	srv, app, _, hl, c := undoSite(t)
	rl.fakeLevels = hl.fakeLevels
	app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return sinceRecent{rl, visits} })
	return srv.URL, app, c
}

// The first line of the section is the mockup's "[N] pull requests merged
// · See them": the pull requests merged since the last visit, each once;
// without any, no line (#3783).
func TestSinceLastSummaryLine(t *testing.T) {
	t.Parallel()
	last := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	rl := &recentLevels{list: []store.RecentChange{{Setting: levels.Label, By: store.Who{ID: "2", Login: "bob"}, At: last.Add(time.Minute), Before: nil, After: "ready"}}}
	site, app, c := sinceSiteApp(t, rl, &sinceVisits{last: last})
	addEvents(app,
		events.Event{At: last.Add(-time.Hour), Kind: events.PRMerged, PR: 9},
		events.Event{At: last.Add(time.Minute), Kind: events.PRMerged, PR: 11},
		events.Event{At: last.Add(2 * time.Minute), Kind: events.PRMerged, PR: 11},
		events.Event{At: last.Add(3 * time.Minute), Kind: events.PRMerged, PR: 12},
	)
	_, page := get(t, c, site+"/r/acme/app/today")
	sec := sinceSection(page)
	inOrder(t, sec, "2 pull requests merged", `<a href="/r/acme/app/report">See them</a>`, "Task label", "bob · ")
	// The place for what needs you says it too, while nothing does.
	wantAll(t, page, `<p class="today-since">2 pull requests merged since you were last here.`)
	if strings.Contains(sec, " stuck") {
		t.Errorf("says something is stuck when nothing is:\n%s", sec)
	}
	// What holds work is counted; a test that failed at random isn't.
	settleBackground(t, app) // the first page's read would replace the cards seeded here
	d := cardsOf(app, "acme/app")
	d.Stuck = stuckLines(changeLinks{}, "acme/app", []stuck.Item{{Kind: stuck.NoChanges, Ref: "#7", Why: "why"}, {Kind: stuck.FlakyTest, Ref: "TestRace", Why: "why", Copy: "task"}})
	seedCards(app, d)
	_, page = get(t, c, site+"/r/acme/app/today")
	wantAll(t, sinceSection(page), "2 pull requests merged · 1 stuck")

	// No merge since the visit: no line.
	rl2 := &recentLevels{list: rl.list}
	site2, _, c2 := sinceSiteApp(t, rl2, &sinceVisits{last: last})
	_, page = get(t, c2, site2+"/r/acme/app/today")
	if sec := sinceSection(page); sec == "" || strings.Contains(sec, "merged") || strings.Contains(sec, "See them") {
		t.Errorf("a summary line with nothing to say:\n%s", sec)
	}
}

func TestSinceLastSummaryWords(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		v    sinceLastView
		want string
	}{
		{sinceLastView{}, ""},
		{sinceLastView{Merged: 1}, "1 pull request merged"},
		{sinceLastView{Merged: 3, Stuck: 1}, "3 pull requests merged · 1 stuck"},
		{sinceLastView{Stuck: 2}, "2 stuck"},
	} {
		if got := c.v.Summary(); got != c.want {
			t.Errorf("%+v: %q, want %q", c.v, got, c.want)
		}
	}
}

// No section, and no card, on a first visit, when nothing changed since
// the last one, or for someone not signed in (no person to keep a visit
// for).
func TestSinceLastNone(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	for name, c := range map[string]struct {
		last     time.Time
		signedIn bool
	}{
		"first visit":   {time.Time{}, true},
		"nothing since": {at.Add(time.Hour), true},
		"not signed in": {at.Add(-time.Hour), false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rl := &recentLevels{list: []store.RecentChange{{Setting: levels.MaxPerHour, Version: 1, By: store.Who{ID: "1", Login: "alice"}, At: at, Before: 1, After: 2}}}
			visits := &sinceVisits{last: c.last}
			var site string
			cl := noFollow()
			if c.signedIn {
				site, cl = sinceSite(t, rl, visits)
			} else {
				site, _ = recentSite(t, func(fl *fakeLevels) LevelsStore { rl.fakeLevels = fl; return sinceRecent{rl, visits} })
			}
			code, page := get(t, cl, site+"/r/acme/app/today")
			if code != http.StatusOK {
				t.Fatalf("status %d", code)
			}
			if strings.Contains(page, "Since you were last here") || sinceSection(page) != "" {
				t.Fatalf("section shown:\n%s", sinceSection(page))
			}
			if _, _, _, n := visits.seen(); !c.signedIn && n != 0 {
				t.Errorf("kept a visit for nobody: %d calls", n)
			}
		})
	}
}

var sinceForm = regexp.MustCompile(`(?s)<form method="post" action="/r/acme/app/rules/undo" class="ui-act">(.*?)</form>`)

// sinceForms are the hidden fields of each Undo in the section.
func sinceForms(section string) []url.Values {
	var out []url.Values
	for _, m := range sinceForm.FindAllStringSubmatch(section, -1) {
		f := url.Values{}
		for _, h := range regexp.MustCompile(`<input type="hidden" name="(\w+)" value="([^"]*)">`).FindAllStringSubmatch(m[1], -1) {
			f.Set(h[1], html.UnescapeString(h[2]))
		}
		out = append(out, f)
	}
	return out
}

// Undo on Today goes through the Rules page's Undo: one that makes
// anything looser saves nothing and asks "Looser:" first, listing the
// looser line. Only admins see Undo, and one sent by anyone else is
// refused with nothing saved.
func TestSinceLastUndoLooserAsks(t *testing.T) {
	t.Parallel()
	site, app, h, hl, c := restoreSite(t, 2)
	visits := &sinceVisits{last: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)}
	app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return sinceHist{recentHist{hl}, visits} })
	_, page := get(t, c, site+"/r/acme/app/today")
	sec := sinceSection(page)
	forms := sinceForms(sec)
	if len(forms) != 1 || forms[0].Get("setting") != string(levels.MaxPerHour) {
		t.Fatalf("want one Undo, on merges per hour: %v\n%s", forms, sec)
	}
	if !strings.Contains(sec, "Merges per hour: not set → 2") || !strings.Contains(sec, "octo · ") || !strings.Contains(sec, ">Undo</button>") || !strings.Contains(sec, "Undo and Restore ask first when they make anything looser.") {
		t.Fatalf("section:\n%s", sec)
	}
	saves := len(hl.savesMade())
	code, loc := undoPost(t, c, site, "/r/acme/app/rules/undo", forms[0])
	if code != http.StatusSeeOther || !strings.Contains(loc, "/r/acme/app/rules?undo="+string(levels.MaxPerHour)+"&v=") {
		t.Fatalf("undo: %d %s", code, loc)
	}
	if len(hl.savesMade()) != saves || perHourOwn(hl) != 2 {
		t.Fatal("a looser undo saved before Use it")
	}
	_, page = get(t, c, site+loc)
	if !strings.Contains(page, undoPerHourLine) || !strings.Contains(page, ">Use it</button>") {
		t.Fatalf("no question:\n%s", page)
	}

	// Someone who isn't an admin: no Undo, and one sent anyway is refused.
	h.mu.Lock()
	h.octo = "write"
	h.mu.Unlock()
	app.permMu.Lock()
	app.perms = nil
	app.permMu.Unlock()
	_, page = get(t, c, site+"/r/acme/app/today")
	if sec := sinceSection(page); sec == "" || len(sinceForms(sec)) != 0 || strings.Contains(sec, "Undo") {
		t.Fatalf("Undo shown to someone who isn't an admin:\n%s", sec)
	}
	if code, _ := undoPost(t, c, site, "/r/acme/app/rules/undo", forms[0]); code != http.StatusForbidden {
		t.Fatalf("undo by a non-admin: %d, want 403", code)
	}
	if len(hl.savesMade()) != saves || perHourOwn(hl) != 2 {
		t.Fatal("a non-admin's undo saved")
	}
}

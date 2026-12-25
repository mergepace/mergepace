package web

import (
	"context"
	"html"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/settings"
)

// Team › How much shows the Reviewers at once and Agent starts a day in
// force from the levels above the repository, with where each comes from,
// not the server's defaults (#4553); a change pressed on what the page
// shows is saved, not refused as changed meanwhile.
func TestUsageShowsReviewersAndStartsFromLevels(t *testing.T) {
	t.Parallel()
	u := newUsageSite(t, "admin")
	fl := heldLevels(u.app)
	u.app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return fl })
	fl.set(&fl.org, levelsOrg, levels.ReviewParallel, levels.Entry{Value: 3})
	fl.setWorkspace(levels.StartBudget, levels.Entry{Value: 5})
	u.app.LevelsChanged()
	row := func(page, key string) string {
		_, r, _ := strings.Cut(page, `id="usage-row-`+key+`"`)
		r, _, _ = strings.Cut(r, `id="usage-row-`)
		return r
	}
	b := html.UnescapeString(u.page())
	if r := row(b, settings.UsageReviewers); !strings.Contains(r, "From organization acme") || !strings.Contains(r, `value="4"`) {
		t.Errorf("Reviewers at once row:\n%s", r)
	}
	if r := row(b, settings.UsageStarts); !strings.Contains(r, "From organization acme") || !strings.Contains(r, `value="6"`) {
		t.Errorf("Agent starts a day row:\n%s", r)
	}
	if r := row(b, settings.UsageMost); strings.Contains(r, "From ") || !strings.Contains(r, "default 8") {
		t.Errorf("Most agents at once row:\n%s", r)
	}

	// One fewer start, pressed on the page: stricter, so saved at once at
	// the repository's level.
	if code, _, body := u.post(url.Values{settings.UsageStarts: {"4"}, "v": {u.version()}, "back": {"team"}}); code != http.StatusSeeOther {
		t.Fatalf("one fewer start: %d\n%s", code, body)
	}
	if got := heldWritten(fl)[levels.StartBudget]; got != 4 {
		t.Fatalf("Agent starts a day at the level = %v, want 4", got)
	}
	if b := u.page(); !strings.Contains(row(b, settings.UsageStarts), "Set here") || !strings.Contains(row(b, settings.UsageReviewers), "From organization acme") {
		t.Errorf("after the save:\n%s", b)
	}
}

// #4718: a press on one row of "How much" saves only that row. The
// repository's own Reviewers at once and Agent starts a day are stricter
// than the levels above it, and stay so; the "Saved:" line names only the
// row pressed.
func TestUsageSaveKeepsStricterRowValues(t *testing.T) {
	t.Parallel()
	u := newUsageSite(t, "admin")
	fl := heldLevels(u.app)
	u.app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return fl })
	fl.set(&fl.org, levelsOrg, levels.ReviewParallel, levels.Entry{Value: 3})
	fl.setWorkspace(levels.StartBudget, levels.Entry{Value: 5})
	u.app.LevelsChanged()
	st := u.app.Settings.For("acme/app")
	st.ReviewParallel, st.DailyStarts = 1, 2
	if err := u.app.Settings.Set(st); err != nil {
		t.Fatal(err)
	}
	// The first read of the page moves the stricter copies to the level
	// (#4553), so the version the press sends is the one after it.
	u.page()
	code, loc, body := u.post(url.Values{settings.UsageMost: {"6"}, "v": {u.version()}, "back": {"team"}})
	if code != http.StatusSeeOther {
		t.Fatalf("press Most: %d\n%s", code, body)
	}
	// Each value the save wrote, last one kept: Most is 6, and the other
	// two are the repository's own 1 and 2 (the first read moved them to the
	// level), never the older levels' values. A missing value fails too.
	w := heldWritten(fl)
	if a, ok := w[levels.Agents].(levels.AgentRange); !ok || a.Most != 6 {
		t.Errorf("Most at the level = %v, want 6", w[levels.Agents])
	}
	if v := w[levels.ReviewParallel]; v != any(1) {
		t.Errorf("Reviewers at once at the level = %v, want the row's 1", v)
	}
	if v := w[levels.StartBudget]; v != any(2) {
		t.Errorf("Agent starts a day at the level = %v, want the row's 2", v)
	}
	q, err := url.Parse(loc)
	if err != nil {
		t.Fatal(err)
	}
	if cs := q.Query()["c"]; len(cs) != 1 || !strings.HasPrefix(cs[0], settings.UsageMost+":") {
		t.Fatalf("the Saved line names %q, want only Most", cs)
	}
}

// #4718: a press that changes two values (Most, and Fewest down with it)
// names both in the "Saved:" line, not only the row pressed.
func TestUsageSavedNamesEveryValueChanged(t *testing.T) {
	t.Parallel()
	u := newUsageSite(t, "admin")
	st := u.app.Settings.For("acme/app")
	st.MinAgents, st.MaxAgents = 3, 10
	if err := u.app.Settings.Set(st); err != nil {
		t.Fatal(err)
	}
	code, loc, body := u.post(url.Values{settings.UsageMost: {"2"}, "v": {u.version()}, "back": {"team"}})
	if code != http.StatusSeeOther {
		t.Fatalf("press Most: %d\n%s", code, body)
	}
	q, err := url.Parse(loc)
	if err != nil {
		t.Fatal(err)
	}
	cs := q.Query()["c"]
	var named []string
	for _, c := range cs {
		named = append(named, strings.SplitN(c, ":", 2)[0])
	}
	slices.Sort(named)
	if want := []string{settings.UsageFewest, settings.UsageMost}; !slices.Equal(named, want) {
		t.Fatalf("the Saved line names %q, want %q", named, want)
	}
}

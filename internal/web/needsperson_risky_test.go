package web

import (
	"context"
	"errors"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/mergerule"
)

type memHidden struct {
	mu   sync.Mutex
	keys map[string][]string // repo (lower case) + " " + kind
	by   map[string]string   // key → who
	fail bool
}

func (m *memHidden) HideNeedsYou(_ context.Context, repo, kind string, keys []string, by string, _ time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail {
		return errors.New("database away")
	}
	k := strings.ToLower(repo) + " " + kind
	for _, key := range keys {
		if !slices.Contains(m.keys[k], key) {
			m.keys[k] = append(m.keys[k], key)
			m.by[key] = by
		}
	}
	return nil
}

func (m *memHidden) NeedsYouHidden(_ context.Context, repo, kind string) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail {
		return nil, errors.New("database away")
	}
	return slices.Clone(m.keys[strings.ToLower(repo)+" "+kind]), nil
}

func (m *memHidden) setFail(fail bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.fail = fail
}

func (m *memHidden) hidden() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.keys["acme/app "+riskyNewKind])
}

// riskyNewOld is a copy of the default risky-files list saved before its
// last three patterns were added, with one pattern of its own.
func riskyNewOld() []string {
	return append(slices.Clone(mergerule.Sensitive[:len(mergerule.Sensitive)-3]), "deploy/**")
}

// riskyNewSite is heldSite (octo signed in with permission perm) whose
// rules keep riskyNewOld, hiding Needs you items in db.
func riskyNewSite(t *testing.T, perm string) (*Server, *memHidden, func(path string, v url.Values) (int, string), func() string) {
	t.Helper()
	srv, app, c, _ := heldSite(t, perm)
	saveLines(t, app, riskyRules(riskyNewOld()))
	db := &memHidden{keys: map[string][]string{}, by: map[string]string{}}
	app.NeedsHidden = db
	// press posts to path under the repository's.
	press := func(path string, v url.Values) (int, string) {
		t.Helper()
		code, _, body := postHX(t, c, srv.URL, "/r/acme/app"+path, v)
		return code, html.UnescapeString(body)
	}
	live := func() string {
		t.Helper()
		_, body := get(t, c, srv.URL+"/r/acme/app/live")
		return html.UnescapeString(body)
	}
	return app, db, press, live
}

// #5656: rules that keep an old copy of the risky-files list show one Needs
// you row naming how many patterns aren't covered, with Add them and Not
// these. Add them saves the copy following the list (the marker, every
// pattern it had kept: only stricter) and the row is gone.
func TestRiskyNewAddThem(t *testing.T) {
	t.Parallel()
	app, db, press, live := riskyNewSite(t, "admin")
	body := live()
	newest := mergerule.Sensitive[len(mergerule.Sensitive)-1]
	if !strings.Contains(body, "Add 3 risky-file patterns") || !strings.Contains(body, newest) ||
		!strings.Contains(body, `action="/r/acme/app/risky-files/add"`) || !strings.Contains(body, `action="/r/acme/app/risky-files/not-these"`) {
		t.Fatalf("Needs you doesn't show the new risky patterns with Add them and Not these:\n%s", body)
	}
	code, body := press(riskyNewAddPath, nil)
	if code != http.StatusOK || strings.Contains(body, "risky-file pattern") {
		t.Fatalf("Add them = %d, want the row gone:\n%s", code, body)
	}
	got := savedMerge(app).Rules[1].When.Touches
	if got[0] != mergerule.RiskyMarker || !sameSet(got[1:], riskyNewOld()) {
		t.Fatalf("saved %v, want the marker and the old copy", got)
	}
	if len(db.hidden()) != 0 {
		t.Errorf("Add them hid %v", db.hidden())
	}
	// Pressed again (another admin, another copy): nothing to add.
	if code, body := press(riskyNewAddPath, nil); code != http.StatusOK || !strings.Contains(body, riskyNewGone) {
		t.Fatalf("second Add them = %d:\n%s", code, body)
	}
}

// Not these keeps the patterns posted that are still missing as hidden,
// with who; the row comes back only for patterns nobody hid. A pattern
// posted that isn't missing is never kept.
func TestRiskyNewNotThese(t *testing.T) {
	t.Parallel()
	app, db, press, live := riskyNewSite(t, "admin")
	n := len(mergerule.Sensitive)
	two := []string{mergerule.Sensitive[n-3], mergerule.Sensitive[n-2]}
	code, body := press(riskyNewHidePath, url.Values{"pattern": {two[0], two[1], "not/a/risky/one/**"}})
	if code != http.StatusOK || !strings.Contains(body, "Add 1 risky-file pattern") {
		t.Fatalf("Not these on two = %d, want one left:\n%s", code, body)
	}
	db.mu.Lock()
	by := db.by[two[0]]
	db.mu.Unlock()
	if got := db.hidden(); !sameSet(got, two) || by != "octo" {
		t.Fatalf("hidden %v by %q, want the two by octo", got, by)
	}
	code, body = press(riskyNewHidePath, url.Values{"pattern": {mergerule.Sensitive[n-1]}})
	if code != http.StatusOK || strings.Contains(body, "risky-file pattern") {
		t.Fatalf("Not these on the last = %d, want the row gone:\n%s", code, body)
	}
	if body := live(); strings.Contains(body, "risky-file pattern") {
		t.Errorf("the row is back:\n%s", body)
	}
	// The rules are as they were: Not these changes no rule.
	if got := savedMerge(app).Rules[1].When.Touches; !slices.Equal(got, riskyNewOld()) {
		t.Errorf("Not these changed the rules: %v", got)
	}
	// Nothing left to hide: refused as gone, nothing kept.
	if code, body := press(riskyNewHidePath, url.Values{"pattern": {"not/a/risky/one/**"}}); code != http.StatusOK || !strings.Contains(body, riskyNewGone) {
		t.Fatalf("Not these on nothing = %d:\n%s", code, body)
	}
	if slices.Contains(db.hidden(), "not/a/risky/one/**") {
		t.Error("a pattern that wasn't missing was kept")
	}
}

// Only an admin may answer (fail closed): someone with write access sees
// the row without the buttons, and a press of theirs, or an agent's call,
// changes nothing. A database that can't be saved to hides nothing and
// says to try again; one that can't be read hides nothing either, so the
// row shows.
func TestRiskyNewRefused(t *testing.T) {
	t.Parallel()
	app, db, press, live := riskyNewSite(t, "write")
	body := live()
	if !strings.Contains(body, "risky-file pattern") || strings.Contains(body, "/risky-files/add") || !strings.Contains(body, "An admin can add them.") {
		t.Fatalf("a writer's Needs you:\n%s", body)
	}
	for _, path := range []string{riskyNewAddPath, riskyNewHidePath} {
		if code, body := press(path, url.Values{"pattern": {mergerule.Sensitive[0]}}); code != http.StatusOK || !strings.Contains(body, riskyNewRefused) {
			t.Fatalf("writer's %s = %d:\n%s", path, code, body)
		}
	}
	if got := savedMerge(app).Rules[1].When.Touches; !slices.Equal(got, riskyNewOld()) || len(db.hidden()) != 0 {
		t.Fatalf("a writer's press changed the rules %v or hid %v", got, db.hidden())
	}
	for _, path := range []string{riskyNewAddPath, riskyNewHidePath} {
		req := httptest.NewRequest(http.MethodPost, "/r/acme/app"+path, strings.NewReader("pattern=x"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Authorization", "Bearer agent-key")
		req.SetPathValue("owner", "acme")
		req.SetPathValue("name", "app")
		w := httptest.NewRecorder()
		if path == riskyNewAddPath {
			app.riskyNewAdd(w, req)
		} else {
			app.riskyNewHide(w, req)
		}
		if w.Code < 400 {
			t.Fatalf("an agent's %s = %d %q, want refused", path, w.Code, w.Body.String())
		}
	}
	if got := savedMerge(app).Rules[1].When.Touches; !slices.Equal(got, riskyNewOld()) {
		t.Fatalf("an agent's call changed the rules: %v", got)
	}

	_, adb, apress, alive := riskyNewSite(t, "admin")
	adb.setFail(true)
	last := mergerule.Sensitive[len(mergerule.Sensitive)-1]
	if code, body := apress(riskyNewHidePath, url.Values{"pattern": {last}}); code != http.StatusOK || !strings.Contains(body, riskyNewSaveProblem) {
		t.Fatalf("Not these with the database away = %d:\n%s", code, body)
	}
	if body := alive(); !strings.Contains(body, "Add 3 risky-file patterns") {
		t.Fatalf("hidden can't be read: the row doesn't show:\n%s", body)
	}
	adb.setFail(false)
	if len(adb.hidden()) != 0 {
		t.Fatalf("hidden with the database away: %v", adb.hidden())
	}
}

// No row when the rules follow the list (the marker), have no copy of it,
// or are locked by this server's settings (nobody here can add them).
func TestRiskyNewNoRow(t *testing.T) {
	t.Parallel()
	for name, list := range map[string][]string{
		"following": {mergerule.RiskyMarker, "deploy/**"},
		"own list":  {"deploy/**", "infra/**"},
		"locked":    riskyNewOld(),
	} {
		srv, app, c, _ := heldSite(t, "admin")
		if name == "locked" {
			app.Config.Lock.Merge.Mode = config.LockLocked
		}
		saveLines(t, app, riskyRules(list))
		if _, body := get(t, c, srv.URL+"/r/acme/app/live"); strings.Contains(body, "risky-file pattern") {
			t.Errorf("%s: a row:\n%s", name, body)
		}
	}
}

// Customize's note and the row count the same patterns (riskyNewOf), and
// Add them on the row switches every old copy, changing nothing it was
// given.
func TestRiskyNewSharedCount(t *testing.T) {
	t.Parallel()
	_, app, _ := mergeSite(t)
	p := riskyRules(riskyNewOld())
	p.Rules = append(p.Rules, mergerule.Rule{When: mergerule.Cond{Touches: mergerule.Sensitive[1:]}, Then: mergerule.Outcome{Kind: mergerule.Never}})
	v := app.customizeFor(context.Background(), "acme/app", linesOf(p), p.Default, p, true)
	if n := v.Lines[1].Conds[0].NewRisky; n != len(riskyNewOf(riskyNewOld())) || n != 3 {
		t.Fatalf("Customize counts %d, riskyNewOf %d", n, len(riskyNewOf(riskyNewOld())))
	}
	if got := riskyNew(p); len(got) != 4 || !slices.Contains(got, mergerule.Sensitive[0]) {
		t.Fatalf("riskyNew = %v, want the 3 and the trimmed line's 1", got)
	}
	before := slices.Clone(p.Rules[1].When.Touches)
	q := followRiskyCopies(p)
	if !slices.Equal(p.Rules[1].When.Touches, before) {
		t.Error("followRiskyCopies changed what it was given")
	}
	if len(riskyNew(q)) != 0 || q.Rules[0].When.Touches != nil || q.Rules[2].When.Touches[0] != mergerule.RiskyMarker {
		t.Errorf("after: %+v", q.Rules)
	}
}

// #4498: an agent not accepted yet and Watching only are Needs you items
// the banner counts ("N things need you", "and N more"), and the banner's
// text shows times in the viewer's time zone, as the list does.

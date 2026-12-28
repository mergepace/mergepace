package web

import (
	"context"
	"html"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/store"
)

// sizeDB is startsDB with what the store keeps of each connection's size
// (#1362): whether a person picked it, and the size read from its runs.
// ChangeLauncher sets and clears the pick as the store's trigger does
// (migration 0225), and keeps each change it saved.
type sizeDB struct {
	*startsDB
	mu     sync.Mutex
	picked map[string]bool
	read   map[string]string
	last   store.LauncherChange
	failed bool // TierStates fails
}

// TiersRead answers only the launchers nobody picked a size for, as the
// store does.
func (d *sizeDB) TiersRead(_ context.Context, ids []string) (map[string]string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := map[string]string{}
	for _, id := range ids {
		if t, ok := d.read[id]; ok && !d.picked[id] {
			out[id] = t
		}
	}
	return out, nil
}

func (d *sizeDB) TierStates(_ context.Context, ids []string) (map[string]store.TierState, error) {
	d.startsDB.mu.Lock()
	saved := map[string]bool{}
	for id := range d.startsDB.saved {
		saved[id] = true
	}
	d.startsDB.mu.Unlock()
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.failed {
		return nil, ErrNoDatabase
	}
	out := map[string]store.TierState{}
	for _, id := range ids {
		if saved[id] {
			out[id] = store.TierState{Picked: d.picked[id], Read: d.read[id]}
		}
	}
	return out, nil
}

func (d *sizeDB) ChangeLauncher(ctx context.Context, repo, id string, from launcher.Launcher, to store.LauncherChange) (bool, error) {
	ok, err := d.startsDB.ChangeLauncher(ctx, repo, id, from, to)
	if !ok || err != nil {
		return ok, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.last = to
	switch {
	case to.Automatic:
		d.picked[id] = false
	case to.PickTier || to.Tier != launcher.TierOf(from):
		d.picked[id] = true
	}
	return true, nil
}

// pickedNow is whether launcher id's size is picked now.
func (d *sizeDB) pickedNow(id string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.picked[id]
}

// lastSave is the change the store saved last (zero before any).
func (d *sizeDB) lastSave() store.LauncherChange {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.last
}

// sizeSite is connSite with sizes: the builder l-b's size nobody picked,
// read from its runs as read; the reviewer l-r's picked (standard).
func sizeSite(t *testing.T, read string) (site string, db *sizeDB, browser *http.Client) {
	t.Helper()
	site, app, sdb, browser, _ := connSite(t)
	settleBackground(t, app)
	db = &sizeDB{startsDB: sdb, picked: map[string]bool{"l-b": false, "l-r": true}, read: map[string]string{"l-b": read, "l-r": "strong"}}
	app.Launch.Store = db
	return site, db, browser
}

// Team names a connection's size as the dispatcher uses it: read from its
// runs while nobody picked one, strong or light, and never over a size a
// person picked (#1362).
func TestTeamShowsReadSize(t *testing.T) {
	t.Parallel()
	for _, read := range []string{"strong", "light"} {
		site, _, browser := sizeSite(t, read)
		_, page := getTeam(t, browser, site+"/r/acme/app/agents")
		page = html.UnescapeString(page)
		for _, w := range []string{">Change<span class=\"sr-only\"> Builder · " + read + "</span>", ">Change<span class=\"sr-only\"> Reviewer · standard</span>"} {
			if !strings.Contains(page, w) {
				t.Errorf("read %s: the page lacks %q", read, w)
			}
		}
		if strings.Contains(page, "Builder · standard") {
			t.Errorf("read %s: the builder is named by its saved tier", read)
		}
		if form := changeForm(t, browser, site, "l-b"); !strings.Contains(form, "Builder · "+read) {
			t.Errorf("read %s: the Change form names it by its saved tier", read)
		}
	}
}

// Change offers Automatic, checked when nobody picked a size; saving
// another field leaves it Automatic; picking a size picks it, Standard
// too; choosing Automatic clears the pick, asking "Looser:" first when
// the size read lets it take larger tasks (#1362).
func TestChangeTierAutomatic(t *testing.T) {
	t.Parallel()
	site, db, browser := sizeSite(t, "strong")
	const path = "/r/acme/app/agents/launcher-change"
	form := changeForm(t, browser, site, "l-b")
	for _, w := range []string{`name="tier" value="auto" checked> Automatic`, "Read from the model its runs report: Strong now", `name="tier" value="standard">`} {
		if !strings.Contains(form, w) {
			t.Errorf("the form lacks %q:\n%s", w, form)
		}
	}
	post := func(id, tier string, more url.Values) (int, http.Header, string) {
		t.Helper()
		v := url.Values{"launcher": {id}, "v": {formValue(t, changeForm(t, browser, site, id), "v")}, "role": {"builder"}, "tier": {tier}, "runs_as": {"mallory"}}
		for k, x := range more {
			v[k] = x
		}
		code, hd, body := postHX(t, browser, site, path, v)
		return code, hd, html.UnescapeString(body)
	}

	// Another field: it stays Automatic.
	code, hd, body := post("l-b", "auto", url.Values{"token": {"tok-new-b"}})
	onlyRow(t, code, hd, body, "Saved: new token.")
	if s := db.lastSave(); !s.Automatic || s.PickTier || s.Tier != "standard" || db.pickedNow("l-b") {
		t.Fatalf("saving another field picked the size: %+v", s)
	}
	if !strings.Contains(changeForm(t, browser, site, "l-b"), `value="auto" checked`) {
		t.Error("after another change Automatic isn't checked")
	}

	// Standard picked over Automatic (read strong): smaller tasks, saved
	// at once as a pick.
	code, hd, body = post("l-b", "standard", nil)
	onlyRow(t, code, hd, body, "Saved: tier Automatic (Strong) → Standard.")
	if s := db.lastSave(); s.Automatic || !s.PickTier || !db.pickedNow("l-b") {
		t.Fatalf("Standard over Automatic isn't a pick: %+v", s)
	}
	if form := changeForm(t, browser, site, "l-b"); !strings.Contains(form, `value="standard" checked`) || strings.Contains(form, `value="auto" checked`) {
		t.Errorf("a picked Standard shows as Automatic:\n%s", form)
	}

	// Back to Automatic, read as strong: larger tasks, so "Looser:" first.
	code, hd, body = post("l-b", "auto", nil)
	if code != http.StatusOK || hd.Get("HX-Retarget") != "#change-ask-l-b" ||
		!strings.Contains(body, "Looser:</strong> Tier Standard → Strong: it gets bigger tasks (Security and sensitive code).") {
		t.Fatalf("Automatic read as stronger didn't ask first: %d %v\n%s", code, hd, body)
	}
	if !db.pickedNow("l-b") {
		t.Fatal("saved before the yes button")
	}
	confirm := formValue(t, body, "confirm")
	code, hd, body = post("l-b", "auto", url.Values{"confirm": {confirm}})
	onlyRow(t, code, hd, body, "Saved: tier Standard → Automatic (Strong).")
	if s := db.lastSave(); !s.Automatic || s.Tier != "standard" || db.pickedNow("l-b") {
		t.Fatalf("Automatic didn't clear the pick: %+v", s)
	}
	// The dispatcher's read (TiersRead) answers it again.
	if got, _ := db.TiersRead(context.Background(), []string{"l-b"}); got["l-b"] != "strong" {
		t.Fatalf("read %v", got)
	}

	// A picked size going to Automatic read as smaller asks nothing.
	db.mu.Lock()
	db.read["l-r"] = "light"
	db.mu.Unlock()
	code, hd, body = post("l-r", "auto", url.Values{"role": {"reviewer"}})
	onlyRow(t, code, hd, body, "Saved: tier Standard → Automatic (Light).")
	if db.pickedNow("l-r") {
		t.Fatal("Automatic left the reviewer picked")
	}
}

// When whether a size was picked can't be read, Change doesn't offer
// Automatic and refuses it, so a Save never clears a pick nobody saw.
func TestChangeTierAutomaticUnknown(t *testing.T) {
	t.Parallel()
	site, db, browser := sizeSite(t, "strong")
	db.mu.Lock()
	db.failed = true
	db.mu.Unlock()
	form := changeForm(t, browser, site, "l-r")
	if strings.Contains(form, `value="auto"`) || !strings.Contains(form, `value="standard" checked`) {
		t.Fatalf("Automatic offered while the sizes can't be read:\n%s", form)
	}
	v := url.Values{"launcher": {"l-r"}, "v": {formValue(t, form, "v")}, "role": {"reviewer"}, "tier": {"auto"}, "runs_as": {"mallory"}}
	_, _, body := postHX(t, browser, site, "/r/acme/app/agents/launcher-change", v)
	if !strings.Contains(html.UnescapeString(body), "Pick the tier again: Light, Standard or Strong.") || !db.pickedNow("l-r") {
		t.Fatalf("Automatic taken while the sizes can't be read:\n%s", body)
	}
}

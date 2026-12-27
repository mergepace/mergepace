package web

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/pathsuggest"
	"github.com/mergepace/mergepace/internal/reviewkinds"
	"github.com/mergepace/mergepace/internal/web/panels"
	"github.com/mergepace/mergepace/internal/web/reviewkindsui"
)

// kindSite is a panel site with migrations in its tree and 2 saved merges,
// one of them of a migration.
func kindSite(t *testing.T) (*panelSite, *pickerFake) {
	t.Helper()
	p := newPanelSite(t)
	host := &pickerFake{head: "c1", paths: []string{"db/migrations/1.sql", "db/migrations/2.sql", "main.go"}}
	p.app.pickerHost = host
	p.app.MergedFiles = historyMerges{merges: []pathsuggest.Merge{{Files: []string{"db/migrations/2.sql"}}, {Files: []string{"main.go"}}}}
	return p, host
}

func (p *panelSite) kinds() []reviewkinds.Kind {
	ks, _ := p.saved(levels.Kinds).([]reviewkinds.Kind)
	return ks
}

// The whole way, on the page: Add one, Turn on, change it, turn it off. Each
// press that loosens asks first, and Undo puts the list back.
func TestReviewersForSomeFiles(t *testing.T) {
	t.Parallel()
	p, _ := kindSite(t)
	db := reviewkindsui.ID("Database")
	const add = "/panel/" + reviewkindsui.AddID

	p.raw(http.MethodGet, add+"?live=1", nil) // the panel's own second look reads the files
	body := p.open("reviewers")
	wantIn(t, "nothing on", body, "Reviewers for some files", "Add one", add)
	wantNotIn(t, "nothing on", body, "Kinds of work")
	body = p.open(reviewkindsui.AddID)
	wantIn(t, "add", panelText(body), "This repository has 2 migration and SQL files. It would have read 1 of the last 2 pull requests.", "Files that match", "Every pull request", "Turn on")
	body = p.raw(http.MethodPost, add, p.form(reviewkindsui.AddID)) // as it opens: the first one, on its files
	wantIn(t, "on", body, "Saved: Database is on", "Undo")
	wantNotIn(t, "on", body, `class="ui-looser"`)
	if ks := p.kinds(); len(ks) != 1 || !ks[0].Needed() || ks[0].Every() {
		t.Fatalf("saved %+v", ks)
	}
	wantIn(t, "a row", panelText(p.open("reviewers")), "Database", "2 files · needed · 1 of the last 2 pull requests")

	at := "/panel/" + db
	press := func(name string, form url.Values, asks string) {
		t.Helper()
		before := p.kinds()
		body := p.raw(http.MethodPost, at, form)
		if asks == "" {
			wantNotIn(t, name, body, `class="ui-looser"`)
			wantIn(t, name, body, "Saved: ")
			return
		}
		wantIn(t, name, body, `class="ui-looser"`, asks)
		if now := p.kinds(); len(now) != len(before) || now[0].Advice != before[0].Advice || !slices.Equal(now[0].Files, before[0].Files) {
			t.Fatalf("%s was saved before its question was answered: %+v", name, now)
		}
		wantIn(t, name, p.raw(http.MethodPost, at, rawForm(panelUseIt(body))), "Saved: ")
	}
	with := func(kv ...string) url.Values {
		f := p.form(db)
		for i := 0; i < len(kv); i += 2 {
			f.Set(kv[i], kv[i+1])
		}
		return f
	}
	press("every pull request", with("calls", "every"), "")
	press("back to files", with("calls", "files"), "no longer reads every pull request")
	press("advice only", with("needed", "advice"), "advice only")
	press("needed", with("needed", "needed"), "")
	press("fewer files", with("files", "**/*.sql"), "no longer reads")
	if ks := p.kinds(); len(ks) != 1 || !slices.Equal(ks[0].Files, []string{"**/*.sql"}) || !ks[0].Needed() {
		t.Fatalf("saved %+v", ks)
	}
	off := with(panels.TurnField, "off")
	press("off", off, "no longer reviews")
	if ks := p.kinds(); len(ks) != 1 || !ks[0].NoReview {
		t.Fatalf("off saved %+v, want what builders are told kept", ks)
	}
	wantIn(t, "its panel", panelText(p.open(db)), "This reviewer is off")
}

// Undo of turning one on is turning it off: it asks, then the list is as it
// was.
func TestUndoTurningAKindOn(t *testing.T) {
	t.Parallel()
	p, _ := kindSite(t)
	const add = "/panel/" + reviewkindsui.AddID
	p.raw(http.MethodGet, add+"?live=1", nil)
	saved := p.raw(http.MethodPost, add, p.form(reviewkindsui.AddID))
	path, form := panelButton(t, saved, "Undo")
	body := p.raw(http.MethodPost, path, rawForm(form))
	wantIn(t, "undo", body, `class="ui-looser"`, "is turned off")
	wantIn(t, "undone", p.raw(http.MethodPost, path, rawForm(panelUseIt(body))), "Saved: back as it was")
	if ks := p.kinds(); len(ks) != 0 {
		t.Errorf("still on: %+v", ks)
	}
}

// Opening the panels reads no code host: the files not kept yet are read
// behind the panel, and one that can't be read leaves the panel usable.
func TestKindPanelsNeverWaitForTheHost(t *testing.T) {
	t.Parallel()
	p, host := kindSite(t)
	host.fail = true
	body := p.open(reviewkindsui.AddID)
	if _, heads, trees, _ := host.counts(); heads+trees != 0 {
		t.Errorf("opening the panel read the code host: %d heads, %d trees", heads, trees)
	}
	wantIn(t, "asks again behind it", body, reviewkindsui.AddID+"?live=1")
	wantNotIn(t, "no guess", panelText(body), "found no files")
	body = p.raw(http.MethodGet, "/panel/"+reviewkindsui.AddID+"?live=1", nil)
	wantIn(t, "unread", panelText(body), "Database", "Turn on")
	form := p.form(reviewkindsui.AddID)
	form.Set("kind", "Speed")
	refused := p.raw(http.MethodPost, "/panel/"+reviewkindsui.AddID, form)
	wantIn(t, "no files", panelText(refused), "Nothing was saved: Name the files Speed reads", "Its files, one a line")
	if ks := p.kinds(); len(ks) != 0 {
		t.Errorf("saved %+v", ks)
	}
}

// One set for the workspace shows closed, and a press on it is refused; so is
// a form from before somebody else's save.
func TestKindSetAboveStaysClosed(t *testing.T) {
	t.Parallel()
	p, _ := kindSite(t)
	k := reviewkinds.Kind{Name: "Database", Files: []string{"**/*.sql"}, Text: "Locks", Size: reviewkinds.SizeStrong}
	p.hl.set(&p.hl.org, levelsOrg, levels.Kinds, levels.Entry{Value: []reviewkinds.Kind{k}})
	db := reviewkindsui.ID("Database")
	body := p.open(db)
	wantIn(t, "closed", panelText(body), "set above this repository")
	wantNotIn(t, "closed", panelText(body), "Turn off", "Save")
	p.raw(http.MethodPost, "/panel/"+db, url.Values{panels.TurnField: {"off"}, panels.VersionField + "kinds": {"0"}})
	if e := p.hl.org.Level.Settings[levels.Kinds]; len(e.Value.([]reviewkinds.Kind)) != 1 {
		t.Errorf("the workspace's is gone: %+v", e)
	}
	if ks := p.kinds(); len(ks) != 0 {
		t.Errorf("the repository saved %+v", ks)
	}
	form := p.form(reviewkindsui.AddID)
	form.Set("kind", "Tests")
	form.Set("calls", "every")
	form.Set(panels.VersionField+"kinds", "999")
	wantIn(t, "stale", p.raw(http.MethodPost, "/panel/"+reviewkindsui.AddID, form), "Nothing was saved")
	if ks := p.kinds(); len(ks) != 0 {
		t.Errorf("an old form saved %+v", ks)
	}
}

// Someone who may not change the repository sees what is on and is offered
// nothing.
func TestKindsForAReader(t *testing.T) {
	t.Parallel()
	p, _ := kindSite(t)
	p.hl.set(&p.hl.repo, levelsRepo, levels.Kinds, levels.Entry{Value: []reviewkinds.Kind{{Name: "Database", Files: []string{"**/*.sql"}, Text: "Locks", Size: reviewkinds.SizeStrong}}})
	p.setPerm("write")
	body := panelText(p.open("reviewers"))
	wantIn(t, "reader", body, "Database")
	wantNotIn(t, "reader", body, "Add one")
	p.raw(http.MethodPost, "/panel/"+reviewkindsui.ID("Database"), url.Values{panels.TurnField: {"off"}, panels.VersionField + "kinds": {"1"}})
	if ks := p.kinds(); len(ks) != 1 || strings.TrimSpace(ks[0].Name) != "Database" {
		t.Errorf("a reader changed it: %+v", ks)
	}
}

package web

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/launcher"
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

// databaseOn is Add one's form turning Database on, on the files its admin
// names.
func databaseOn(p *panelSite) url.Values {
	f := p.form(reviewkindsui.AddID)
	f.Set("kind", "Database")
	f.Set("calls", "files")
	f.Set("files", "**/migrations/**\n**/*.sql")
	return f
}

func (p *panelSite) kinds() []reviewkinds.Kind {
	ks, _ := p.saved(levels.Kinds).([]reviewkinds.Kind)
	return ks
}

// The whole way, on the page: Add one, Turn on, change it, turn it off. Each
// press that loosens asks first, and Undo puts the list back.
func TestKindsOfWork(t *testing.T) {
	t.Parallel()
	p, _ := kindSite(t)
	db := reviewkindsui.ID("Database")
	const add = "/panel/" + reviewkindsui.AddID

	p.raw(http.MethodGet, add+"?live=1", nil) // the panel's own second look reads the files
	for _, panel := range []string{"builders", "reviewers"} {
		body := p.open(panel)
		wantIn(t, "nothing on", body, "Add one", add+"?from="+panel)
		if n := strings.Count(body, ">Kinds of work<"); n != 1 {
			t.Errorf("%s has %d parts called Kinds of work, want the block alone", panel, n)
		}
	}
	body := p.open(reviewkindsui.AddID)
	wantIn(t, "add", panelText(body), "Files that match", "Every pull request", "Pull requests with a label", "Turn on")
	wantNotIn(t, "add", panelText(body), "Ask one of your agents") // no agent to ask here
	body = p.raw(http.MethodPost, add, databaseOn(p))
	wantIn(t, "on", body, "Saved: Database is on", "Undo")
	wantNotIn(t, "on", body, `class="ui-looser"`)
	if ks := p.kinds(); len(ks) != 1 || !ks[0].Needed() || ks[0].Every() || ks[0].Builders == nil || !ks[0].Builders.On {
		t.Fatalf("saved %+v", ks)
	}
	for _, panel := range []string{"builders", "reviewers"} {
		wantIn(t, "a row in "+panel, panelText(p.open(panel)), "Database 2 files · builders told · review needed")
	}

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
	press("builders not told", with("told", "off"), "") // nothing waited for it
	press("told again", with("told", "on"), "")
	press("no review", with("needed", "off"), "no longer reviews")
	if ks := p.kinds(); len(ks) != 1 || !ks[0].NoReview || !ks[0].Builders.On {
		t.Fatalf("no review saved %+v, want what builders are told kept", ks)
	}
	press("reviewed again", with("needed", "needed"), "")
	press("off", with(panels.TurnField, "off"), "is turned off")
	if ks := p.kinds(); len(ks) != 0 {
		t.Fatalf("off saved %+v", ks)
	}
	wantIn(t, "its panel", panelText(p.open(db)), "This kind is off")
}

// Back leads to the panel the kind was opened from, also after a press, and
// "These agents first" lists the connections that start builders.
func TestKindPanelBackAndConnections(t *testing.T) {
	t.Parallel()
	p, _ := kindSite(t)
	p.app.Launch.Store = &fakeLaunchers{saved: map[string]launcher.Launcher{
		"l-1": {ID: "l-1", Repo: "acme/app", Kind: "hook", Role: launcher.RoleBuilder},
		"l-2": {ID: "l-2", Repo: "acme/app", Kind: "hook", Role: launcher.RoleBuilder, Tier: "strong"},
		"l-3": {ID: "l-3", Repo: "acme/app", Kind: "hook", Role: launcher.RoleReviewer},
	}}
	p.hl.set(&p.hl.repo, levelsRepo, levels.Kinds, levels.Entry{Value: []reviewkinds.Kind{{Name: "Database", Files: []string{"**/*.sql"}, Text: "Locks", Size: reviewkinds.SizeStrong}}})
	at := "/panel/" + reviewkindsui.ID("Database")
	body := p.raw(http.MethodGet, at+"?from=reviewers", nil)
	wantIn(t, "from reviewers", body, `hx-get="/r/acme/app/panel/reviewers"`, `action="/r/acme/app`+at+`?from=reviewers"`)
	wantIn(t, "connections", body, "These agents first", `<option value="l-1">Builder · standard</option>`, `<option value="l-2">Builder · strong</option>`)
	wantNotIn(t, "connections", body, "l-3")
	form := p.form(reviewkindsui.ID("Database"))
	form.Set("told", "on")
	form.Set("first", "l-2")
	body = p.raw(http.MethodPost, at+"?from=reviewers", form)
	wantIn(t, "after a press", body, "Saved: Database is changed", `hx-get="/r/acme/app/panel/reviewers"`, `<option value="l-2" selected>`)
	if ks := p.kinds(); len(ks) != 1 || ks[0].Builders == nil || ks[0].Builders.Connection != "l-2" {
		t.Errorf("saved %+v", ks)
	}
	wantIn(t, "opened by itself", p.open(reviewkindsui.ID("Database")), `hx-get="/r/acme/app/panel/builders"`)
}

// Undo of turning one on is turning it off: it asks, then the list is as it
// was.
func TestUndoTurningAKindOn(t *testing.T) {
	t.Parallel()
	p, _ := kindSite(t)
	const add = "/panel/" + reviewkindsui.AddID
	p.raw(http.MethodGet, add+"?live=1", nil)
	saved := p.raw(http.MethodPost, add, databaseOn(p))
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

// Adding a kind offers to ask one of the team's agents which files, one run
// said first. Asking starts that run for the kind and saves nothing: the kind
// stays off until an admin accepts the agent's files. A run that can't start
// says why.
func TestKindsAskAnAgent(t *testing.T) {
	t.Parallel()
	p, _ := kindSite(t)
	p.app.Launch.Store = &fakeLaunchers{saved: map[string]launcher.Launcher{
		"l-1": {ID: "l-1", Repo: "acme/app", Kind: "hook", Role: launcher.RoleImprover},
	}}
	var mu sync.Mutex
	var asked []string
	status := dispatch.SetupStarted
	p.app.Launch.StartKindFiles = func(_ context.Context, repo, kind string) (dispatch.SetupResult, error) {
		mu.Lock()
		defer mu.Unlock()
		asked = append(asked, repo+" "+kind)
		return dispatch.SetupResult{Status: status}, nil
	}
	const add = "/panel/" + reviewkindsui.AddID
	form := p.form(reviewkindsui.AddID)
	form.Set("kind", "Database")
	body := p.raw(http.MethodGet, add+"?live=1&kind=Database", nil)
	wantIn(t, "add", panelText(body), "Ask one of your agents which files", "Uses one run of your agents.")
	form.Set("calls", "ask")
	body = p.raw(http.MethodPost, add, form)
	wantIn(t, "asked", panelText(body), "An agent is looking for the files Database reads.")
	mu.Lock()
	got := slices.Clone(asked)
	status = dispatch.SetupNoConnection
	mu.Unlock()
	if !slices.Equal(got, []string{"acme/app Database"}) {
		t.Fatalf("asked %v, want one run for Database", got)
	}
	if ks := p.kinds(); len(ks) != 0 {
		t.Fatalf("asking turned a kind on: %+v", ks)
	}
	wantIn(t, "can't start", panelText(p.raw(http.MethodPost, add, form)), "Nothing was started: no connection takes the improver role now.")
}

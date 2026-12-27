package web

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/featurelist"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/merging"
	"github.com/mergepace/mergepace/internal/web/panels"
	"github.com/mergepace/mergepace/internal/web/ui"
)

// Find and Merging say whether "Folders that need no tests" does anything
// from what is kept: a code host that never answers holds neither up.
func TestNeedsNoTestsDoesntWaitForTheHost(t *testing.T) {
	t.Parallel()
	gate := make(chan struct{})
	t.Cleanup(func() { close(gate) })
	hold := func(app *Server) {
		settleBackground(t, app)
		app.RepoIDs = heldIDs(gate)
	}
	p := newPanelSite(t)
	sp := panelSpot{repo: "acme/app", base: "/r/acme/app"}
	r := httptest.NewRequest(http.MethodGet, "/r/acme/app/merging", nil)
	v := readPanelValues(t.Context(), p.app, r, sp)
	hold(p.app)
	kept(t, "the panel", func() {
		if _, ok := sp.feature(t.Context(), p.app, "notests"); !ok {
			t.Error("not offered while nobody can tell")
		}
	})
	over, cancel := context.WithCancel(t.Context())
	cancel()
	v.ctx = over // the page's own time is up
	kept(t, "Merging", func() {
		if len(mergingSections(v, merging.Facts{})) == 0 {
			t.Error("Merging has no rows")
		}
	})
	ps, app := findSite(t)
	mustHave(t, "before", ps.found("ana", "teapot", "acme/app"), "of app")
	hold(app)
	kept(t, "Find", func() {
		mustHave(t, "Find", ps.found("ana", "no tests", "acme/app"), "/r/acme/app/merging?open=notests")
	})
}

// Pause's panel keeps to its own time while the repository's ID can't be read,
// and then says that it can't tell.
func TestPausePanelKeepsToItsTime(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	settleBackground(t, p.app)
	gate := make(chan struct{})
	t.Cleanup(func() { close(gate) })
	p.app.RepoIDs = heldIDs(gate)
	over, cancel := context.WithCancel(t.Context())
	cancel()
	panel := &ui.Panel{ID: "pause", Row: &ui.Row{}}
	kept(t, "Pause", func() {
		pausePanel(over, p.app, asOcto(t, p, httptest.NewRequest(http.MethodGet, "/r/acme/app/panel/pause", nil)), panelSpot{repo: "acme/app", base: "/r/acme/app"}, panel)
	})
	if !strings.Contains(panel.Problem, "can't tell just now") || panel.Save != nil {
		t.Errorf("%q, %+v", panel.Problem, panel.Save)
	}
}

// heldIDs reads repositories' IDs from a code host that answers nothing until
// gate is closed.
func heldIDs(gate <-chan struct{}) *github.RepoIDs {
	return &github.RepoIDs{Fetch: func(ctx context.Context, _, _ string) (string, error) {
		select {
		case <-gate:
		case <-ctx.Done():
		}
		return "", github.ErrIDUnknown
	}}
}

// kept fails when do waits for a code host that is held.
func kept(t *testing.T, what string, do func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); do() }()
	select {
	case <-done:
	case <-time.After(5 * time.Second): // the read it must not wait for takes 10
		t.Errorf("%s waited for the code host", what)
		<-done
	}
}

// followed presses "Use the workspace's value" in panel id.
func (p *panelSite) followed(id string) string {
	p.t.Helper()
	form := panelForm(p.open(id))
	form.Set("turn", "follow")
	_, _, body := p.hx(http.MethodPost, "/r/acme/app/panel/"+id, form)
	return body
}

// "Use the workspace's value" gives a setting up whole. A part of it the panel
// doesn't show, and that isn't the workspace's, is named before it goes.
func TestFollowNamesWhatItDoesntShow(t *testing.T) {
	t.Parallel()
	t.Run("agents at once", func(t *testing.T) {
		t.Parallel()
		p := newPanelSite(t)
		p.hl.setWorkspace(levels.Agents, levels.Entry{Value: levels.AgentRange{Fewest: 1, Most: 8}})
		own := levels.AgentRange{Fewest: 4, Most: 20}
		p.hl.set(&p.hl.repo, levelsRepo, levels.Agents, levels.Entry{Value: own})
		p.app.LevelsChanged()
		body := p.followed("atonce")
		has(t, body, `class="ui-looser"`, "Fewest agents at once, 4 → 1")
		if p.saved(levels.Agents) != own {
			t.Fatalf("saved %v without a yes", p.saved(levels.Agents))
		}
		p.hx(http.MethodPost, "/r/acme/app/panel/atonce", panelUseIt(body))
		if p.saved(levels.Agents) != nil {
			t.Errorf("after a yes it is still %v", p.saved(levels.Agents))
		}
		// The same fewest as the workspace's is nothing to name.
		p.hl.set(&p.hl.repo, levelsRepo, levels.Agents, levels.Entry{Value: levels.AgentRange{Fewest: 1, Most: 20}})
		p.app.LevelsChanged()
		lacks(t, p.followed("atonce"), "Also changes")
	})
	t.Run("how careful", func(t *testing.T) {
		t.Parallel()
		p := newPanelSite(t)
		p.app.Config.Lock.Merge = config.MergeLock{Mode: config.LockOpen}
		above, _ := mergerule.Preset("only_docs")
		p.hl.setWorkspace(levels.Merge, levels.Entry{Value: above})
		own, _ := mergerule.Preset("only_docs")
		own = panels.WithRisky(own, mergerule.Outcome{Kind: mergerule.People, People: 2})
		own.Preset, own.AgentChecks, own.NeedsNoTests = "", true, []string{"notes/**"}
		own.Review.OtherPerson = true
		p.hl.set(&p.hl.repo, levelsRepo, levels.Merge, levels.Entry{Value: own})
		p.app.LevelsChanged()
		body := p.followed("level")
		has(t, body, `class="ui-looser"`, "Risky files, 2 people → A person", "Whose approval counts, Only another person → Any reviewer",
			"Checks an agent ran, Yes → No", "Folders that need no tests, notes/** → None")
		if got, _ := p.saved(levels.Merge).(mergerule.Policy); !got.AgentChecks {
			t.Fatal("given up without a yes")
		}
		p.hx(http.MethodPost, "/r/acme/app/panel/level", panelUseIt(body))
		if p.saved(levels.Merge) != nil {
			t.Error("a yes didn't give it up")
		}
	})
}

// halfLevels runs after once a change is saved at levels, before what is kept
// with the repository is; with refuse, every later save at levels fails.
type halfLevels struct {
	*histLevels
	after  func()
	refuse bool
}

var errHalfRefused = errors.New("refused")

func (h *halfLevels) Save(ctx context.Context, level levels.Ref, who store.Who, changes []store.Change) (int64, error) {
	if h.refuse && h.after == nil {
		return 0, errHalfRefused
	}
	v, err := h.histLevels.Save(ctx, level, who, changes)
	if after := h.after; err == nil && after != nil {
		h.after = nil
		after()
	}
	return v, err
}

// pressHalf answers two questions of "Tests fail at random" in one save, one
// kept at levels and one with the repository, while somebody else changes the
// second one in between: with backFails the levels refuse to put the first back.
func pressHalf(t *testing.T, script, backFails bool) (p *panelSite, half *halfLevels, body string) {
	t.Helper()
	p = newPanelSite(t)
	half = &halfLevels{histLevels: p.hl, refuse: backFails}
	p.app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return half })
	form := panelForm(p.open("flaky"))
	form.Set("ci.rerun_failed_on_main", "on")
	form.Set("ci.rerun_stopped_on_pulls", "on")
	_, _, body = p.hx(http.MethodPost, "/r/acme/app/panel/flaky", form)
	has(t, body, `class="ui-looser"`)
	half.after = func() { rowChanges(t, p.app) }
	if script {
		_, _, body = p.hx(http.MethodPost, "/r/acme/app/panel/flaky", panelUseIt(body))
	} else {
		_, body = postPage(t, p.c, p.srv.URL, "/r/acme/app/panel/flaky", panelUseIt(body))
	}
	return p, half, body
}

// A save that went half way, and can't be put back, says which part is saved,
// with Undo for it, and never that nothing was.
func TestHalfASaveSaysWhichHalf(t *testing.T) {
	t.Parallel()
	for _, script := range []bool{true, false} {
		p, half, body := pressHalf(t, script, true)
		if p.saved(levels.RerunFailedOnMain) != true {
			t.Fatalf("script %v: the first half isn't saved:\n%s", script, panelText(body))
		}
		has(t, body, "Only a part was saved. The rest wasn", "Saved: ")
		lacks(t, body, "Nothing was saved")
		undo := panelUndoRe.FindStringSubmatch(body)
		if undo == nil {
			t.Fatalf("script %v: no Undo for what was saved", script)
		}
		half.refuse = false
		p.save("flaky", url.Values{"undo": {strings.ReplaceAll(undo[1], "&amp;", "&")}})
		if p.saved(levels.RerunFailedOnMain) == true {
			t.Errorf("script %v: Undo left the half that was saved", script)
		}
	}
}

// rowChanges is somebody else turning on a choice kept with acme/app.
func rowChanges(t *testing.T, app *Server) {
	t.Helper()
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.RerunStopped = true }); err != nil {
		t.Error(err)
	}
}

// A panel saves its questions together or none: when what is kept with the
// repository can't be saved after the levels' part, that part is put back, and
// nothing says it was saved (TestHalfASaveSaysWhichHalf: when that fails too).
func TestPanelSavesAllOrNone(t *testing.T) {
	t.Parallel()
	for _, script := range []bool{true, false} {
		p, _, body := pressHalf(t, script, false)
		if got := p.saved(levels.RerunFailedOnMain); got != nil {
			t.Errorf("script %v: the levels' part stayed saved: %v\n%s", script, got, panelText(body))
		}
		has(t, body, "Nothing was saved")
		lacks(t, body, "Saved: ", "Only a part was saved")
		if panelUndoRe.MatchString(body) {
			t.Errorf("script %v: an Undo for nothing", script)
		}
		for _, e := range p.app.Events.Recent("acme/app", 100) {
			if e.Kind == events.SettingChanged {
				t.Errorf("script %v: What happened tells of a save that didn't: %s", script, e.Detail)
			}
		}
	}
}

// What would refuse the second part refuses the save before the first.
func TestPanelChecksBothPartsFirst(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	r := asOcto(t, p, httptest.NewRequest(http.MethodPost, "/r/acme/app/panel/flaky", nil))
	sp := panelSpot{repo: "acme/app", base: "/r/acme/app"}
	f, _ := sp.feature(t.Context(), p.app, "flaky")
	save := &panelSave{panelValues: readPanelValues(t.Context(), p.app, r, sp), f: f}
	rowChanges(t, p.app)
	changes := []panels.Change{{Key: "ci.rerun_failed_on_main", Setting: levels.RerunFailedOnMain, Value: false, Text: "off"}, {Key: "ci.rerun_stopped_on_pulls", Text: "off"}, {Key: "ci.rerun_reported_flaky_on_pulls", Text: "off"}}
	if res, code := save.save(changes, "x"); code != http.StatusConflict || res.Saved != "" {
		t.Errorf("%d %+v", code, res)
	}
	if n := len(p.hl.savesMade()); n != 0 {
		t.Errorf("%d saves at levels before the refusal", n)
	}
}

// asOcto is r from the browser signed in on p.
func asOcto(t *testing.T, p *panelSite, r *http.Request) *http.Request {
	t.Helper()
	at, err := url.Parse(p.srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	for _, ck := range p.c.Jar.Cookies(at) {
		r.AddCookie(ck)
	}
	return r
}

// panelParts are answers to the questions a person types in, for panels whose
// questions are parts of one setting.
var panelParts = map[string][2]string{
	"usage_budgets": {"5M", "7M"}, "agent_detection": {"one/", "two/"}, "agent_detection.accounts": {"bot-one", "bot-two"},
	"biggest_task": {"5M", "7M"}, "run_usage.builder": {"2M", "3M"}, "run_usage.reviewer": {"2M", "3M"}, "run_usage.planner": {"2M", "3M"}, "run_usage.improver": {"2M", "3M"},
	"suggestions.ranges.review_parallel": {"1 to 2", "1 to 3"}, "suggestions.ranges.agents": {"4 to 8", "4 to 9"}, "suggestions.ranges.max_open_per_folder": {"1 to 2", "1 to 3"},
	"pr_checklist.code_files": {"src/**", "lib/**"}, "pr_checklist.test_files": {"test/**", "tests/**"}, "pr_checklist.docs_files": {"doc/**", "docs/**"}, "pr_checklist.change_note_files": {"notes/**", "news/**"},
}

// Several parts of one setting saved together go back together, with settings
// at levels and on a server that keeps none.
func TestUndoPutsBackEveryPart(t *testing.T) {
	t.Parallel()
	for _, atLevels := range []bool{true, false} {
		tried := []string{}
		for _, f := range featurelist.All() {
			of := map[levels.Setting]int{}
			for _, a := range f.Asks {
				if set, ok := panels.SettingOf(a.Key); ok {
					of[set]++
				}
			}
			if !slices.ContainsFunc(slices.Collect(maps.Values(of)), func(n int) bool { return n > 1 }) {
				continue
			}
			if undoesEveryPart(t, f, atLevels) {
				tried = append(tried, f.ID)
			}
		}
		// Without levels only the checklist can be saved: the others say so.
		want := []string{"z_ranges", "hours", "budget", "z_usage", "z_big", "r2", "z_listfiles", "z_det"}
		if !atLevels {
			want = []string{"r2", "z_listfiles"}
		}
		if !slices.Equal(tried, want) {
			t.Errorf("levels %v: tried %v, want %v", atLevels, tried, want)
		}
	}
}

// undoesEveryPart answers all of f's questions in one save, twice, and undoes
// each; false when f can't be changed there.
func undoesEveryPart(t *testing.T, f featurelist.Feature, atLevels bool) bool {
	t.Helper()
	var p *panelSite
	if atLevels {
		p = newPanelSite(t)
	} else {
		site, app := settingsSite(t)
		p = &panelSite{t: t, srv: site, app: app, c: noFollow()}
	}
	r := httptest.NewRequest(http.MethodGet, "/r/acme/app/panel/"+f.ID, nil)
	if atLevels {
		r = asOcto(t, p, r)
	}
	now := func() *panelValues {
		return readPanelValues(t.Context(), p.app, r, panelSpot{repo: "acme/app", base: "/r/acme/app"})
	}
	if now().Value(f.Asks[0].Key).Locked != "" {
		return false
	}
	kept := func() string {
		st := p.app.Settings.For("acme/app")
		st.UpdatedAt, st.UpdatedBy = time.Time{}, ""
		st.DailyStarts = 0 // the server's own number may be written out, or not
		v := []any{st}
		if atLevels {
			p.hl.fakeLevels.mu.Lock()
			defer p.hl.fakeLevels.mu.Unlock()
			if p.hl.repo != nil {
				for _, a := range f.Asks {
					set, _ := panels.SettingOf(a.Key)
					v = append(v, p.hl.repo.Level.Settings[set].Value)
				}
			}
		}
		b, _ := json.Marshal(v)
		return string(b)
	}
	at := "/r/acme/app/panel/" + f.ID
	for n := range 2 {
		set := url.Values{}
		for _, a := range f.Asks {
			text := panelParts[a.Key][n]
			if len(a.Choices) > 0 {
				text = a.Choices[(n+1)%len(a.Choices)].Value
			}
			if text != "" {
				set.Set(a.Key, text)
				set.Set("v."+a.Key, now().Value(a.Key).Version)
			}
		}
		press := func() string {
			_, _, body := p.hx(http.MethodPost, at, set)
			if strings.Contains(body, `class="ui-looser"`) {
				_, _, body = p.hx(http.MethodPost, at, panelUseIt(body))
			}
			return body
		}
		was := kept()
		body := press()
		undo := panelUndoRe.FindStringSubmatch(body)
		if undo == nil || kept() == was {
			t.Fatalf("%s, levels %v: not saved with an Undo\n%s", f.ID, atLevels, panelText(body))
		}
		_, _, body = p.hx(http.MethodPost, at, url.Values{"undo": {undo[1]}})
		if strings.Contains(body, `class="ui-looser"`) {
			_, _, body = p.hx(http.MethodPost, at, panelUseIt(body))
		}
		if got := kept(); strings.ReplaceAll(got, ",null", "") != strings.ReplaceAll(was, ",null", "") || !strings.Contains(body, "back as it was") {
			t.Errorf("%s, levels %v: Undo left\n%s, want\n%s\n%s", f.ID, atLevels, got, was, panelText(body))
		}
		for _, a := range f.Asks { // saved again, for the next round to change
			if set.Has(a.Key) {
				set.Set("v."+a.Key, now().Value(a.Key).Version)
			}
		}
		press()
	}
	return true
}

// Undo puts rules of the repository's own back whole, also without levels:
// no answer of How careful stands for them.
func TestUndoBackToOwnRules(t *testing.T) {
	t.Parallel()
	site, app := settingsSite(t)
	p := &panelSite{t: t, srv: site, app: app, c: noFollow()}
	own := ownFolderRules(t)
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.Merge = &own }); err != nil {
		t.Fatal(err)
	}
	body := p.save("level", url.Values{"merge": {"people_approve"}})
	undo := panelUndoRe.FindStringSubmatch(body)
	if undo == nil {
		t.Fatalf("no Undo\n%s", panelText(body))
	}
	_, _, body = p.hx(http.MethodPost, "/r/acme/app/panel/level", url.Values{"undo": {undo[1]}})
	if strings.Contains(body, `class="ui-looser"`) {
		_, _, body = p.hx(http.MethodPost, "/r/acme/app/panel/level", panelUseIt(body))
	}
	st, _ := app.Settings.Get("acme/app")
	if st.Merge == nil || !slices.ContainsFunc(st.Merge.Rules, func(r mergerule.Rule) bool { return r.Name == "Billing" }) {
		t.Errorf("the folder's rule is gone:\n%s", panelText(body))
	}
}

// No panel waits for a code host that doesn't answer, whoever may change it
// being known. What only the code host knows comes after.
func TestNoPanelWaitsForTheHost(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	p.open("level") // who may change this is known
	settleBackground(t, p.app)
	blockReads(t, p.app)
	n := 0
	for _, f := range featurelist.All() {
		at := "/r/acme/app/panel/"
		if _, ok := (panelSpot{repo: "acme/app"}).feature(t.Context(), p.app, f.ID); !ok {
			if at = "/settings/panel/"; f.Page != featurelist.Settings {
				continue
			}
		}
		n++
		done := make(chan string, 1)
		go func() {
			_, _, body := p.hx(http.MethodGet, at+f.ID, nil)
			done <- body
		}()
		select {
		case body := <-done:
			if f.ID == "helper" || f.ID == "z_sees" {
				if !strings.Contains(body, "live=1") {
					t.Errorf("%s doesn't ask again for who runs the organization", f.ID)
				}
			}
		case <-time.After(5 * time.Second):
			t.Errorf("panel %s waited for the code host", f.ID)
		}
	}
	if n < 60 {
		t.Errorf("only %d panels opened", n)
	}
	// An answer that is kept needs no second look.
	p.app.permMu.Lock()
	p.app.permsCache().Put(orgRoleKey("acme", "octo", 1), permEntry{perm: github.OrgAdmin, at: p.app.Now()})
	p.app.permMu.Unlock()
	body := p.open("helper")
	has(t, body, "Use my own model key")
	lacks(t, body, "live=1")
}

// An answer that says nothing a panel can show is never taken for done.
func TestPanelSaysWhenItCantTell(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	for name, answer := range map[string]http.HandlerFunc{
		"nothing": func(http.ResponseWriter, *http.Request) {},
		"words":   func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "raw words") },
		"empty":   func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusConflict) },
		"data": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"raw words":1}`)
		},
	} {
		got := ""
		h := panelAnswers(p.app, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost {
				answer(w, r)
				return
			}
			res, _ := r.Context().Value(panelResultKey{}).(panels.Result)
			got = res.Problem
		}))
		r := httptest.NewRequest(http.MethodPost, "/r/acme/app/x", strings.NewReader(url.Values{"panel": {"/r/acme/app/panel/pause"}}.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("HX-Request", "true")
		r.Header.Set("HX-Target", "panel")
		h.ServeHTTP(httptest.NewRecorder(), r)
		if !strings.Contains(got, "Mergepace can't say why here") || strings.Contains(got, "raw words") {
			t.Errorf("%s: the panel says %q", name, got)
		}
	}
}

// Whose form it is, and who sends it, is asked before the panel says which
// name to type.
func TestPanelNameIsAskedAfterTheChecks(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	settleBackground(t, p.app)
	p.app.Launch.Store = &fakeAccounts{} // a database, so an account can be deleted
	o, _ := newOrgPageSite(t, "1", nil, nil)
	o.h = panelAnswers(o.app, o.h)
	form := url.Values{"confirm": {"someone"}, "panel": {"/settings/panel/delme"}}
	press := func(r *http.Request) *http.Request {
		r.Header.Set("HX-Request", "true")
		r.Header.Set("HX-Target", "panel")
		return r
	}
	req, _ := http.NewRequest(http.MethodPost, p.srv.URL+"/account/delete", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "https://elsewhere.example")
	resp, err := p.c.Do(press(req))
	if err != nil {
		t.Fatal(err)
	}
	if body := readAll(t, resp); strings.Contains(body, "to go on.") || !strings.Contains(body, "sent from another site") {
		t.Errorf("another site's form is told the name: %d %s", resp.StatusCode, panelText(body))
	}
	org := url.Values{"name": {"fabrikam"}, "panel": {"/w/fabrikam/panel/ws5"}}
	if code, body := o.post("/w/fabrikam/delete", org, press); code != http.StatusOK || !strings.Contains(body, "Type FABRIKAM to go on.") || !strings.Contains(body, `data-panel="ws5"`) {
		t.Errorf("a wrong name: %d\n%s", code, panelText(body))
	}
	elsewhere := func(r *http.Request) *http.Request {
		r.Header.Set("Origin", "https://elsewhere.example")
		return press(r)
	}
	if code, body := o.post("/w/fabrikam/delete", org, elsewhere); strings.Contains(body, "Type FABRIKAM to go on.") {
		t.Errorf("another site's form is told the workspace's name: %d", code)
	}
}

// While an older copy still runs, its Agents page sends the browser back to
// the address this one sends it on from: the second time it gets the page.
func TestTeamAddressDoesntGoRound(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	const from = "/r/acme/app/team?open=speed&x=1"
	if code, to := undoGet(t, p.c, p.srv.URL+from); code != http.StatusFound || to != "/r/acme/app/agents?open=speed&x=1" {
		t.Fatalf("%d to %q", code, to)
	}
	if code, page := get(t, p.c, p.srv.URL+from); code != http.StatusOK || !strings.Contains(page, "<h1") {
		t.Errorf("sent back: %d, want the page", code)
	}
	if code, to := undoGet(t, p.c, p.srv.URL+"/r/acme/app/team?open=atonce"); code != http.StatusFound || to != "/r/acme/app/agents?open=atonce" {
		t.Errorf("another address: %d to %q", code, to)
	}
}

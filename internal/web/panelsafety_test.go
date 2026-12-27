package web

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/merging"
	"github.com/mergepace/mergepace/internal/web/panels"
)

// Find and Merging say whether "Folders that need no tests" does anything
// from what is kept: a code host that never answers holds neither up.
func TestNeedsNoTestsDoesntWaitForTheHost(t *testing.T) {
	t.Parallel()
	gate := make(chan struct{})
	t.Cleanup(func() { close(gate) })
	hold := func(app *Server) {
		settleBackground(t, app)
		app.RepoIDs = &github.RepoIDs{Fetch: func(ctx context.Context, _, _ string) (string, error) {
			select {
			case <-gate:
			case <-ctx.Done():
			}
			return "", github.ErrIDUnknown
		}}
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

// A panel saves its questions together or none: when what is kept with the
// repository can't be saved after the levels' part, that part is put back.
// Only when putting it back fails too does the panel say which part is
// saved, with Undo for it, and never that nothing was.
func TestPanelSavesAllOrNone(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		script, backFails bool
	}{{true, false}, {false, false}, {true, true}, {false, true}} {
		p := newPanelSite(t)
		half := &halfLevels{histLevels: p.hl, refuse: c.backFails}
		p.app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return half })
		form := panelForm(p.open("flaky"))
		form.Set("ci.rerun_failed_on_main", "on")
		form.Set("ci.rerun_stopped_on_pulls", "on")
		_, _, body := p.hx(http.MethodPost, "/r/acme/app/panel/flaky", form)
		has(t, body, `class="ui-looser"`)
		half.after = func() { // somebody else, meanwhile
			if _, _, err := p.app.Settings.Update("acme/app", func(st *settings.Settings) { st.RerunStopped = true }); err != nil {
				t.Error(err)
			}
		}
		if c.script {
			_, _, body = p.hx(http.MethodPost, "/r/acme/app/panel/flaky", panelUseIt(body))
		} else {
			_, body = postPage(t, p.c, p.srv.URL, "/r/acme/app/panel/flaky", panelUseIt(body))
		}
		if !c.backFails {
			if p.saved(levels.RerunFailedOnMain) == true {
				t.Errorf("%+v: the levels' part stayed saved:\n%s", c, panelText(body))
			}
			has(t, body, "Nothing was saved")
			lacks(t, body, "Only a part was saved")
			continue
		}
		if p.saved(levels.RerunFailedOnMain) != true {
			t.Fatalf("%+v: the first half isn't saved:\n%s", c, panelText(body))
		}
		has(t, body, "Only a part was saved. The rest wasn", "Saved: ")
		lacks(t, body, "Nothing was saved")
		undo := panelUndoRe.FindStringSubmatch(body)
		if undo == nil {
			t.Fatalf("%+v: no Undo for what was saved", c)
		}
		half.refuse = false
		p.save("flaky", url.Values{"undo": {strings.ReplaceAll(undo[1], "&amp;", "&")}})
		if p.saved(levels.RerunFailedOnMain) == true {
			t.Errorf("%+v: Undo left the half that was saved", c)
		}
	}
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

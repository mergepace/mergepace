package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/codehosttest"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/settings"
)

// landHook is a pull_request delivery saying by put label on #42 (action
// labeled) or took it off (unlabeled), ago.
func landHook(app *Server, action, label, by string, ago time.Duration) {
	var p webhookPayload
	body := fmt.Sprintf(`{"action":%q,"repository":{"full_name":"acme/app"},"label":{"name":%q},"sender":{"login":%q},"pull_request":{"number":42,"updated_at":%q}}`,
		action, label, by, time.Now().Add(-ago).UTC().Format(time.RFC3339))
	if err := json.Unmarshal([]byte(body), &p); err != nil {
		panic(err)
	}
	app.noteLandLabel(context.Background(), "pull_request", &p)
}

// landSite is unclaimedSite with merging.land_label set and #42 a person's
// pull request, on a person's branch, for a task nobody claimed, that
// carries the label since by put it on.
func landSite(t *testing.T, by string) (*Server, *prHost) {
	t.Helper()
	app, h := unclaimedSite(t, true)
	app.Settings.Base.Merging.LandLabel = "land"
	h.mu.Lock()
	h.ref, h.labels, h.headBy = "jane/fix", []string{"docs", "Land"}, "octo"
	h.mu.Unlock()
	landAccess(app, "write")
	if by != "" {
		landHook(app, "labeled", "Land", by, time.Hour)
	}
	return app, h
}

// landAccess makes octo's access to acme/app perm ("" can't be looked up),
// lead's write and rando's none.
func landAccess(app *Server, perm string) {
	known := map[string]permEntry{}
	for login, p := range map[string]string{"octo": perm, "lead": "write", "rando": "none"} {
		if p != "" {
			known[permKey(login, 0, "acme/app", true)] = permEntry{perm: p, at: app.Now()}
		}
	}
	app.perms = permsFrom(known)
}

// With merging.land_label on, a pull request with the label merges when the
// merge rules allow it, with no task and on any branch, and only then: the
// label counts when who put it on last has write access or is a listed
// agent, never on a fork, a draft or a branch of Mergepace's own, and every
// hold Mergepace's own merges have still applies (#1563).
func TestLandsByLabel(t *testing.T) {
	t.Parallel()
	host := func(set func(h *prHost)) func(*testing.T, *Server, *prHost) {
		return func(_ *testing.T, _ *Server, h *prHost) { h.mu.Lock(); defer h.mu.Unlock(); set(h) }
	}
	for name, tc := range map[string]struct {
		by     string
		change func(t *testing.T, app *Server, h *prHost)
		merges bool
	}{
		"labelled by someone with write access": {by: "lead", merges: true},
		"labelled by its own author":            {by: "octo", merges: true},
		"labelled by a listed agent": {by: "builder-bot[bot]", merges: true, change: func(_ *testing.T, app *Server, _ *prHost) {
			app.Settings.Base.Agents.Authors = []string{"builder-bot[bot]"}
		}},
		"labelled by an account nobody listed":  {by: "builder-bot[bot]"},
		"labelled by someone who can only read": {by: "octo", change: func(_ *testing.T, app *Server, _ *prHost) { landAccess(app, "read") }},
		"their access can't be read":            {by: "octo", change: func(_ *testing.T, app *Server, _ *prHost) { landAccess(app, "") }},
		"nobody knows who labelled it":          {},
		"the saved changes can't be read": {by: "lead", change: func(_ *testing.T, app *Server, _ *prHost) {
			app.Why = fakeWhy{err: errors.New("database down")}
		}},
		"labelled in an older repository with its name": {by: "lead", change: func(t *testing.T, app *Server, _ *prHost) {
			app.RepoIDs = createdAt(t, app.Now().Add(-time.Minute))
		}},
		"labelled since the repository was made": {by: "lead", merges: true, change: func(t *testing.T, app *Server, _ *prHost) {
			app.RepoIDs = createdAt(t, app.Now().Add(-24*time.Hour))
		}},
		"nobody knows when the repository was made": {by: "lead", change: func(t *testing.T, app *Server, _ *prHost) {
			app.RepoIDs = unknownCreated(t)
			app.RepoIDs.Set("acme/app", "9")
		}},
		"off":                     {by: "lead", change: func(_ *testing.T, app *Server, _ *prHost) { app.Settings.Base.Merging.LandLabel = "" }},
		"Mergepace merges is off": {by: "lead", change: func(_ *testing.T, app *Server, _ *prHost) { app.Settings.Base.Merging.Enabled = false }},
		"another label":           {by: "lead", change: func(_ *testing.T, app *Server, _ *prHost) { app.Settings.Base.Merging.LandLabel = "ship" }},
		"without the label":       {by: "lead", change: host(func(h *prHost) { h.labels = []string{"docs"} })},
		"taken off since":         {by: "lead", change: func(_ *testing.T, app *Server, _ *prHost) { landHook(app, "unlabeled", "land", "octo", time.Minute) }},
		"put back since": {by: "lead", merges: true, change: func(_ *testing.T, app *Server, _ *prHost) {
			landHook(app, "unlabeled", "land", "octo", 30*time.Minute)
			landHook(app, "labeled", "land", "lead", time.Minute)
		}},
		"put back by a reader":       {by: "lead", change: func(_ *testing.T, app *Server, _ *prHost) { landHook(app, "labeled", "land", "rando", time.Minute) }},
		"a fork's":                   {by: "lead", change: host(func(h *prHost) { h.headRepo = `{"full_name":"mallory/app"}` })},
		"a draft":                    {by: "lead", change: host(func(h *prHost) { h.draft = true })},
		"on a branch of Mergepace's": {by: "lead", change: host(func(h *prHost) { h.ref = "mergepace/setup" })},
		"tests failing":              {by: "lead", change: host(func(h *prHost) { h.ci = "failure" })},
		"no review yet":              {by: "lead", change: host(func(h *prHost) { h.comments = `[]` })},
		"paused": {by: "lead", change: func(t *testing.T, app *Server, _ *prHost) {
			if _, err := app.setPause("acme/app", "octo", time.Time{}, mayPause); err != nil {
				t.Fatal(err)
			}
		}},
		"in Hand out work": {by: "lead", change: func(t *testing.T, app *Server, _ *prHost) { setModeForTest(t, app, "acme/app", settings.ModeHandOut) }},
		"in Watch only":    {by: "lead", change: func(t *testing.T, app *Server, _ *prHost) { setModeForTest(t, app, "acme/app", settings.ModeWatch) }},
		"main is broken":   {by: "lead", change: func(_ *testing.T, app *Server, _ *prHost) { redMain(app) }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			app, h := landSite(t, tc.by)
			if tc.change != nil {
				tc.change(t, app, h)
			}
			app.runCheck(context.Background(), "acme/app", 42, 0)
			want := []string(nil)
			if tc.merges {
				want = []string{"PUT squash abc123"}
			}
			if got := merges(h); !reflect.DeepEqual(got, want) {
				ans, _, _ := app.keptDecision("acme/app", 42)
				t.Fatalf("merges %v, want %v (%s %s)", got, want, ans.Why, ans.mergeHeld)
			}
		})
	}
}

// The label taken off between the decision and the merge stops it, and so
// does turning the setting off.
func TestLandLabelTakenOffBeforeTheMerge(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, change := range map[string]func(app *Server){
		"taken off":  func(app *Server) { landHook(app, "unlabeled", "land", "lead", 0) },
		"turned off": func(app *Server) { app.Settings.Base.Merging.LandLabel = "" },
	} {
		app, h := landSite(t, "lead")
		ans, err := app.decideMerge(ctx, "acme/app", 42)
		if err != nil || !ans.Allowed || ans.landLabel == "" {
			t.Fatalf("%s: decided %+v %v", name, ans, err)
		}
		change(app)
		app.mergeAllowed(ctx, ans)
		if got := merges(h); len(got) != 0 {
			t.Errorf("%s: merged %v", name, got)
		}
	}
}

// For the merge rules it is an agent's pull request, and a change to agent
// rules, Mergepace's settings or CI still needs a person, though a reviewer
// approved it.
func TestLandedPullIsAnAgentsForTheRules(t *testing.T) {
	t.Parallel()
	app, h := landSite(t, "lead")
	ans, err := app.decideMerge(context.Background(), "acme/app", 42)
	if err != nil || !ans.facts.ByAgent || !ans.Allowed {
		t.Fatalf("%+v %v, want an agent's, allowed", ans.Decision, err)
	}
	for _, file := range []string{"AGENTS.md", ".mergepace.yml", ".github/workflows/ci.yml"} {
		h.mu.Lock()
		h.files = `[{"filename":"` + file + `"}]`
		h.mu.Unlock()
		app.forgetMerge("acme/app")
		ans, err := app.decideMerge(context.Background(), "acme/app", 42)
		if err != nil || ans.Allowed || ans.Outcome.Kind != mergerule.People {
			t.Errorf("%s: %+v %v, want a person", file, ans.Decision, err)
		}
		app.runCheck(context.Background(), "acme/app", 42, 0)
	}
	if got := merges(h); len(got) != 0 {
		t.Errorf("merged %v", got)
	}
}

// The saved merge says it came by label, in What happened and on the pull
// request's page.
func TestLandedMergeSaysSo(t *testing.T) {
	t.Parallel()
	app, h := landSite(t, "lead")
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if len(merges(h)) != 1 {
		t.Fatal("not merged")
	}
	pr := &webhookPR{Number: 42, Merged: true}
	pr.Head.SHA = "abc123"
	app.recordMerge("acme/app", pr, "person", nil)
	for _, e := range app.Events.Recent("acme/app", 50) {
		if e.Kind == events.MergeRecorded {
			if m := events.ParseMerge(e.Detail); !m.ByLabel || !strings.Contains(mergeRecordedText("#42", e), "by Mergepace, with its landing label on") {
				t.Errorf("saved %q, read as %q", e.Detail, mergeRecordedText("#42", e))
			}
			return
		}
	}
	t.Fatal("the merge wasn't saved")
}

// Only a change of this label is saved, once, with who made it; one put on
// with no time isn't, one taken off with no time counts from now.
func TestNoteLandLabel(t *testing.T) {
	t.Parallel()
	app, _ := landSite(t, "")
	saved := func() (out []string) {
		for _, e := range app.Events.Recent("acme/app", 50) {
			if e.Kind == events.PRLandLabel {
				out = append(out, e.Agent+" "+e.Detail)
			}
		}
		return out
	}
	landHook(app, "labeled", "docs", "lead", time.Hour)
	landHook(app, "synchronize", "land", "lead", time.Hour)
	for range 2 {
		landHook(app, "labeled", "land", "lead", time.Hour)
	}
	if got := saved(); !reflect.DeepEqual(got, []string{"lead added land"}) {
		t.Fatalf("saved %q", got)
	}
	for _, action := range []string{"labeled", "unlabeled"} {
		var p webhookPayload
		if err := json.Unmarshal([]byte(`{"action":"`+action+`","repository":{"full_name":"acme/app"},"label":{"name":"land"},"pull_request":{"number":42}}`), &p); err != nil {
			t.Fatal(err)
		}
		app.noteLandLabel(context.Background(), "pull_request", &p)
	}
	if got := saved(); len(got) != 2 || got[0] != " removed land" {
		t.Fatalf("with no time: saved %q", got)
	}
	app.Settings.Base.Merging.LandLabel = ""
	landHook(app, "labeled", "land", "lead", 0)
	if got := saved(); len(got) != 2 {
		t.Fatalf("off: saved %q", got)
	}
}

// A labelled pull request held only because main moved is brought up to
// date by Mergepace, with no builder; without the label it is left alone.
func TestLandedPullBroughtUpToDate(t *testing.T) {
	t.Parallel()
	for _, labelled := range []bool{true, false} {
		h := newDispatchHost(t)
		for _, c := range []*string{&h.app.Config.BranchUpdates, &h.app.Router.Config.BranchUpdates} {
			*c = "on"
		}
		h.app.Config.Merging.LandLabel, h.app.Router.Config.Merging.LandLabel = "land", "land"
		h.set(func() {
			pull := strings.Replace(agentPull(1, "h1", -time.Hour), "claude/1-x", "jane/fix", 1)
			h.pulls = []string{strings.Replace(pull, `{"number":1,`, `{"number":1,"labels":[{"name":"land"}],`, 1)}
			h.files = map[int]string{1: `[{"filename":"internal/web/a.go","status":"modified"}]`}
			h.updateStatus = map[int]int{1: 202}
		})
		a := answer(1, "h1", github.ChecksPassing, mergerule.ReviewerAgent, true)
		a.base = "main"
		if labelled {
			a.landLabel = "land"
			h.app.Config.Agents.Authors, h.app.Router.Config.Agents.Authors = []string{"ship-bot"}, []string{"ship-bot"}
			h.app.Events.Add(events.Event{At: h.app.Now().Add(-time.Hour), Repo: "acme/app", Kind: events.PRLandLabel, PR: 1, Agent: "ship-bot", Detail: "added land"})
		}
		h.app.keepAnswer(a)
		h.app.noteFreshHeld(&mergeAnswer{Repo: "acme/app", PR: 1, Head: "h1"}, "Waiting: main moved under this pull request", "why", "needs", true)
		f := h.facts(t)
		h.mu.Lock()
		updates := strings.Join(h.updates, ",")
		h.mu.Unlock()
		if want := map[bool]string{true: "1@h1"}[labelled]; updates != want || len(f.Conflicts) != 0 {
			t.Errorf("labelled %v: updated %q, builders %+v, want %q and no builder", labelled, updates, f.Conflicts, want)
		}
	}
}

// Held by the fresh-base rule with a merge train on, it joins the train as
// any other, and not once its label is off.
func TestLandedPullJoinsTheTrain(t *testing.T) {
	t.Parallel()
	for _, off := range []bool{false, true} {
		app, h := landSite(t, "lead")
		f := codehosttest.NewFake()
		f.AddRepo("r1", "acme/app")
		st := app.train()
		st.ops, st.store, st.host, st.ciDelay = &trainOpsFake{f: f, on: true, base: trainSHA("ba5e")}, &memTrains{}, f, 0
		ans := mergeAnswer{Repo: "acme/app", PR: 42, Head: "abc123", CI: "passing", base: "main", Decision: mergeAnswerAllowed(), landLabel: "land", changesKnown: true, tasks: []string{"jane/fix"}}
		ans.Allowed, ans.wasAllowed, ans.brake = false, true, "Waiting: the base branch moved"
		app.trainNoteHeld("acme/app", 42, "abc123", ans.brake)
		if off {
			landHook(app, "unlabeled", "land", "lead", 0)
		}
		app.mergeAllowed(context.Background(), ans)
		if got := app.trainReady("acme/app", app.Now()); (len(got) == 1) == off || len(merges(h)) != 0 {
			t.Errorf("label off %v: ready %v, merged %v", off, got, merges(h))
		}
	}
}

// Saving the label asks for the "Looser:" line first and is one line of What
// happened; taking it out asks nothing.
func TestLandLabelSaveIsLooser(t *testing.T) {
	t.Parallel()
	app, _ := unclaimedSite(t, true)
	base := app.Settings.Base
	off, on := settings.From("acme/app", base), settings.From("acme/app", base)
	label := "land"
	on.LandLabel = &label
	p := &panelSave{panelValues: &panelValues{s: app, base: base}}
	has := func(lines []string) bool {
		return strings.Contains(strings.Join(lines, " "), "Looser: Mergepace will merge a pull request with the label land")
	}
	if !has(p.rowLooser(off, on, nil)) || has(p.rowLooser(on, off, nil)) {
		t.Error("only turning it on asks for the Looser line")
	}
	moves := settingMoves(off, on, base)
	if len(moves) != 1 || !moves[0].looser || moves[0].was != "off" || moves[0].now != "land" {
		t.Errorf("What happened: %+v", moves)
	}
	if back := settingMoves(on, off, base); len(back) != 1 || back[0].looser {
		t.Errorf("turned off: %+v", back)
	}
}

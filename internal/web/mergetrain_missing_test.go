package web

import (
	"context"
	"errors"
	"html"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/codehosttest"
	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/mergequeue"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/store"
)

// pauseTrains is memTrains that also keeps the pause a missing check makes,
// as the database does.
type pauseTrains struct {
	*memTrains
	pause *store.MergeTrainPause
	err   error
}

func (p *pauseTrains) TrainPauses() (TrainPauseStore, error) { return p, nil }

func (p *pauseTrains) EndMergeTrainMissing(_ context.Context, _ string, n int, checks []string, _ time.Time) (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.run == nil || p.run.Number != n || p.run.State != store.MergeTrainTesting {
		return false, nil
	}
	p.pause = &store.MergeTrainPause{Number: n, Checks: checks, BaseBranch: p.run.BaseBranch, Base: p.run.Base}
	p.endLocked(n, store.MergeTrainMissingCheck)
	return true, nil
}

func (p *pauseTrains) MergeTrainPaused(context.Context, string) (store.MergeTrainPause, bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.err != nil || p.pause == nil || p.next != p.pause.Number {
		return store.MergeTrainPause{}, false, p.err
	}
	return *p.pause, true, nil
}

func (p *pauseTrains) MoveMergeTrainPause(_ context.Context, _, before, after string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.pause != nil && p.pause.Base == before {
		p.pause.Base = after
	}
	return nil
}

// rulesAnswer answers what main requires, from githubtest.Routes, and
// leaves every other call to next.
type rulesAnswer struct {
	repo  string       // the repository asked about, when it isn't acme/app
	asked atomic.Int64 // every call
	next  http.RoundTripper
	body  string
}

func (a *rulesAnswer) RoundTrip(r *http.Request) (*http.Response, error) {
	a.asked.Add(1)
	if a.repo != "" {
		r = r.Clone(r.Context())
		r.URL.Path = strings.Replace(r.URL.Path, a.repo, "acme/app", 1)
	}
	routes := githubtest.Routes{"/repos/acme/app/rules/branches/main": a.body}
	if _, ok := routes[r.URL.Path]; !ok {
		return a.next.RoundTrip(r)
	}
	rec := httptest.NewRecorder()
	routes.ServeHTTP(rec, r)
	res := rec.Result()
	res.Request = r
	return res, nil
}

const requiresCLA = `[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"cla"}]}}]`

// missingSite is a site where train #1 of #42 was built at t0 on a branch
// whose checks are all green, but main also requires "cla", which never ran
// there. Another pull request, #43, waits for the next train.
func missingSite(t *testing.T, t0 time.Time, clock func() time.Time) (*Server, *prHost, *pauseTrains, *rulesAnswer) {
	t.Helper()
	app, h, _, _ := emptySuiteSite(t, clock, func() time.Time { return t0.Add(-time.Hour) })
	h.statuses = `{"state":"success","total_count":0}`
	rules := &rulesAnswer{next: app.GitHub.HTTP.Transport, body: requiresCLA}
	app.GitHub.HTTP = &http.Client{Transport: rules, Timeout: app.GitHub.HTTP.Timeout}
	f := codehosttest.NewFake()
	f.AddRepo("r1", "acme/app")
	mem := &pauseTrains{memTrains: &memTrains{next: 1, run: &store.MergeTrain{
		Number: 1, State: store.MergeTrainTesting, Branch: "mergepace/train/1", BaseBranch: "main",
		Base: "c1", Head: "abc123",
		Pulls:   []store.MergeTrainPull{{PR: 42, Head: "abc123" + strings.Repeat("0", 34), After: "abc123"}},
		Started: t0, Updated: t0,
	}}}
	st := app.train()
	st.ops, st.store, st.host, st.ciDelay = realCITrain{&trainOpsFake{f: f, on: true, base: trainSHA("ba5e")}, app}, mem, f, 0
	if _, _, err := app.trainMarkEdit(context.Background(), "acme/app", 43, func(store.TrainMark, bool) (store.TrainMark, store.TrainMarkEdit) {
		return store.TrainMark{Head: trainSHA("43"), Held: "moved", Ready: clock()}, store.TrainMarkSave
	}); err != nil {
		t.Fatal(err)
	}
	clear(app.queue().due)
	return app, h, mem, rules
}

// A train on which only a required check never ran ends with that reason
// within minutes, not after hours, merges nothing, and frees its pull
// requests and the ones that waited for the next train (#418). Until its
// checks had time to appear it goes on, and is read again then.
func TestTrainEndsWhenARequiredCheckNeverRan(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 23, 1, 0, 0, 0, time.UTC)
	now := t0.Add(4 * time.Minute)
	app, h, mem, _ := missingSite(t, t0, func() time.Time { return now })

	trainCIEvent(t, app, 1)
	if got := mem.endedWhy(); len(got) != 0 {
		t.Fatalf("ended %v 4 minutes after it was built", got)
	}
	if j, ok := app.queue().due[checkKey("acme/app", 42)]; !ok || !j.at.Equal(t0.Add(github.SuiteWait)) {
		t.Fatalf("read again at %v (%v), want %v", j.at, ok, t0.Add(github.SuiteWait))
	}

	now = t0.Add(github.SuiteWait)
	clear(app.queue().due)
	trainCIEvent(t, app, 1)
	if got := mem.endedWhy(); !slices.Equal(got, []string{"#1 missing_check"}) {
		t.Fatalf("ended %v, want #1 for the missing check", got)
	}
	if mem.pause == nil || !slices.Equal(mem.pause.Checks, []string{"cla"}) {
		t.Fatalf("pause %+v, want one that names cla", mem.pause)
	}
	if got := merges(h); len(got) != 0 {
		t.Fatalf("merged %v: a missing check never counts as passed", got)
	}
	if got := queuedPRs(app); !got[42] || !got[43] {
		t.Fatalf("checked again: %v, want #42 and #43", got)
	}
	if got := app.trainReady("acme/app", now); len(got) != 0 {
		t.Fatalf("still ready for a train: %v, so none would be brought up to date", got)
	}
}

// While paused no pull request joins a train, and its hold names the check
// and what to do. The pause lifts when the check isn't required any more,
// or the CI files were read at another commit; what can't be read lifts
// nothing.
func TestTrainPausedByAMissingCheck(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		rules, at string
		readErr   error
		joins     bool
	}{
		"nothing changed":         {rules: requiresCLA, at: "c1"},
		"CI files not read yet":   {rules: requiresCLA},
		"CI files read again":     {rules: requiresCLA, at: "c2", joins: true},
		"not required any more":   {rules: `[]`, at: "c1", joins: true},
		"required checks unknown": {rules: `nonsense`, at: "c1"},
		"the pause can't be read": {rules: requiresCLA, at: "c2", readErr: errors.New("down")},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			t0 := time.Date(2026, 12, 23, 1, 0, 0, 0, time.UTC)
			app, _, mem, rules := missingSite(t, t0, func() time.Time { return t0.Add(github.SuiteWait) })
			rules.body = c.rules
			app.Setup = &trainCISetup{queueCISetup: queueCISetup{ci: setupcheck.Yes}, commit: c.at}
			mem.run, mem.err = nil, c.readErr
			mem.pause = &store.MergeTrainPause{Number: 1, Checks: []string{"cla"}, BaseBranch: "main", Base: "c1"}
			ans := mergeAnswer{Repo: "acme/app", PR: 42, Head: trainSHA("42"), wasAllowed: true, base: "main", brake: "moved"}
			app.queue().answers.put("acme/app", 42, keptAnswer{ans: ans, at: t0})
			app.trainNoteHeld("acme/app", 42, ans.Head, ans.brake)
			if got := app.trainCandidate(context.Background(), ans); got != c.joins {
				t.Fatalf("joins a train: %v, want %v", got, c.joins)
			}
			kept, _ := app.queue().answers.get("acme/app", 42)
			why := kept.ans.mergeHeld
			if named := strings.Contains(why, "“cla”") && strings.Contains(why, mergequeue.TrainPrefix+"**"); named != (!c.joins && c.readErr == nil) {
				t.Fatalf("held: %q", why)
			}
		})
	}
}

// A push that changed no CI file takes the pause along, so a merge doesn't
// lift it; one that may have changed them leaves it behind.
func TestTrainPauseFollowsCarriedPushes(t *testing.T) {
	t.Parallel()
	push := webhookPayload{Before: "c1", After: "c2", Commits: []webhookCommit{{Modified: []string{"a.go"}}}}
	for _, carries := range []bool{true, false} {
		s := trainServer("", "")
		s.Setup = &trainCISetup{changed: !carries}
		mem := &pauseTrains{memTrains: &memTrains{next: 1}, pause: &store.MergeTrainPause{Number: 1, Base: "c1"}}
		s.train().store = mem
		s.trainCIAfterPush(context.Background(), "acme/app", &push)
		if want := map[bool]string{true: "c2", false: "c1"}[carries]; mem.pause.Base != want {
			t.Errorf("carried %v: the pause is at %s, want %s", carries, mem.pause.Base, want)
		}
	}
}

// While trains are paused, repo_status, Setup and Rules all say so in the
// same words, naming the check, with no read of the code host; none does
// once the pause is lifted, or without one (#469).
func TestTrainPauseShown(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo := trainRepo("paused")
	saveUpToDate(t, repo, false, true)
	want := mergequeue.Pause{Train: 1, Checks: []string{"cla"}}.Why()
	type site struct {
		app   *Server
		mem   *pauseTrains
		ci    *trainCISetup
		rules *rulesAnswer
	}
	for name, c := range map[string]struct {
		change func(s site)
		shows  bool
	}{
		"paused":                              {func(site) {}, true},
		"no pause":                            {func(s site) { s.mem.pause = nil }, false},
		"CI files read again":                 {func(s site) { s.ci.commit = "c2" }, false},
		"the pause can't be read":             {func(s site) { s.mem.err = errors.New("down") }, false},
		"not required any more, not seen yet": {func(s site) { s.rules.body = `[]` }, true},
		"not required any more, seen by a merge decision": {func(s site) {
			s.rules.body = `[]`
			s.app.trainPaused(ctx, repo)
		}, false},
		"a train runs": {func(s site) {
			s.mem.run = &store.MergeTrain{Number: 2, State: store.MergeTrainTesting, Started: time.Now(), Updated: time.Now()}
			s.mem.next = 2
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			app := trainServer("", "")
			_, ref, _ := mergeSite(t)
			rules := &rulesAnswer{next: ref.GitHub.HTTP.Transport, body: requiresCLA, repo: repo}
			app.GitHub, app.Now, app.Log = ref.GitHub, ref.Now, ref.Log
			app.GitHub.HTTP = &http.Client{Transport: rules}
			ci := &trainCISetup{queueCISetup: queueCISetup{ci: setupcheck.Yes}, commit: "c1"}
			app.Setup = ci
			mem := &pauseTrains{memTrains: &memTrains{next: 1}, pause: &store.MergeTrainPause{Number: 1, Checks: []string{"cla"}, BaseBranch: "main", Base: "c1"}}
			app.train().store = mem
			f := codehosttest.NewFake()
			f.AddRepo("r1", repo)
			app.train().host = f
			app.train().ops = &trainOpsFake{f: f, on: true}
			c.change(site{app, mem, ci, rules})
			before := rules.asked.Load()

			if got := app.trainLine(ctx, repo); (got == "None: "+want) != c.shows {
				t.Errorf("repo_status: %q", got)
			}
			row, ok := app.trainRow(ctx, repo)
			if !ok || (row.Problem == setupcheck.ProblemTrainPaused && row.Detail == want) != c.shows {
				t.Errorf("Setup: %+v %v", row, ok)
			}
			if got := app.trainPauseShown(ctx, repo); (got == want) != c.shows || (got != "") != c.shows {
				t.Errorf("Rules: %q", got)
			}
			if n := rules.asked.Load() - before; n != 0 {
				t.Errorf("%d reads of the code host to show it", n)
			}
		})
	}
}

// Merging says it in the panel of how fast changes merge, for admins and
// readers alike.
func TestRulesPageShowsTrainPause(t *testing.T) {
	t.Parallel()
	srv, app, _ := mergeSite(t)
	mem := &pauseTrains{memTrains: &memTrains{next: 1}}
	app.train().store = mem
	panel := func() string {
		_, _, b := panelHX(t, noFollow(), srv.URL, http.MethodGet, "/r/acme/app/panel/speed", nil)
		return html.UnescapeString(b)
	}
	if strings.Contains(panel(), "never ran when changes were tested together") {
		t.Fatal("a pause shown with none saved")
	}
	mem.mu.Lock()
	mem.pause = &store.MergeTrainPause{Number: 1, Checks: []string{"cla"}, BaseBranch: "main", Base: "c1"}
	mem.mu.Unlock()
	has(t, panel(), "Testing changes together is paused. The required check “cla” never ran when changes were tested together (group #1)")
}

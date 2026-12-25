package deploy

import (
	"context"
	"errors"
	"testing"
	"time"
)

var t0 = time.Date(2026, 11, 19, 9, 0, 0, 0, time.UTC)

// fakeHost answers from fields and counts its reads.
type fakeHost struct {
	passed       time.Time
	seen         []Seen
	err          error
	ciN, deployN int
	gotWorkflow  string
}

func (h *fakeHost) Deploys(_ context.Context, repo, branch, head, workflow string) ([]Seen, error) {
	h.deployN++
	h.gotWorkflow = workflow
	return h.seen, h.err
}

func (h *fakeHost) CIPassed(_ context.Context, repo, commit, workflow string) (time.Time, error) {
	h.ciN++
	return h.passed, h.err
}

// A new commit starts a fresh fact that keeps only when a deploy was last
// seen; the same commit keeps everything.
func TestMoved(t *testing.T) {
	t.Parallel()
	old := Fact{Repo: "acme/app", Branch: "main", Commit: "aaa", First: t0, CIPassed: t0, Deployed: true, LastDeploy: t0, Alerted: true, Checked: t0}
	if got := Moved(old, "acme/app", "main", "AAA", "", t0.Add(time.Hour)); got != old {
		t.Fatalf("same commit: %+v", got)
	}
	got := Moved(old, "acme/app", "main", "bbb", "", t0.Add(time.Hour))
	want := Fact{Repo: "acme/app", Branch: "main", Commit: "bbb", First: t0.Add(time.Hour), LastDeploy: t0}
	if got != want {
		t.Fatalf("new commit: %+v", got)
	}
	// A new way to see deploys: what was seen before is no evidence.
	if got := Moved(old, "acme/app", "main", "aaa", "deploy.yml", t0); !got.LastDeploy.IsZero() || got.Workflow != "deploy.yml" || got.Deployed {
		t.Fatalf("new workflow: %+v", got)
	}
	if got := Moved(Fact{}, "acme/app", "main", "aaa", "", t0); got.Commit != "aaa" || !got.First.Equal(t0) {
		t.Fatalf("no fact yet: %+v", got)
	}
}

// The deploy of the newest commit counts only once it finished and
// succeeded; any deploy of the branch is "seen", whatever its result.
func TestApply(t *testing.T) {
	t.Parallel()
	f := Fact{Commit: "abc", LastDeploy: t0.Add(-48 * time.Hour)}
	got := Apply(f, []Seen{
		{Commit: "abc", At: t0, Done: false},
		{Commit: "abc", At: t0.Add(-time.Minute), Done: true, OK: false},
		{Commit: "old", At: t0.Add(-time.Hour), Done: true, OK: true},
	})
	if got.Deployed || !got.LastDeploy.Equal(t0) {
		t.Fatalf("not finished, failed, or another commit: %+v", got)
	}
	got = Apply(got, []Seen{{Commit: "ABC", At: t0.Add(time.Minute), Done: true, OK: true, Environment: " production\n", URL: "https://app.example.com/"}})
	if !got.Deployed || !got.DeployedAt.Equal(t0.Add(time.Minute)) || got.Environment != "production" || got.URL != "https://app.example.com/" {
		t.Fatalf("deployed: %+v", got)
	}
	// An address that isn't a plain web address is left out.
	for _, u := range []string{"javascript:alert(1)", "ftp://x", "https://", "https://user:pw@x.example", "https://a b", "/relative"} {
		if g := Apply(Fact{Commit: "c"}, []Seen{{Commit: "c", Done: true, OK: true, URL: u}}); !g.Deployed || g.URL != "" {
			t.Errorf("%q: %+v", u, g)
		}
	}
}

// deploy_missing: MissingAfter after CI passed, not deployed, a deploy
// seen within NormallyWithin, once.
func TestMissing(t *testing.T) {
	t.Parallel()
	base := Fact{Commit: "abc", CIPassed: t0, LastDeploy: t0.Add(-24 * time.Hour)}
	at := t0.Add(MissingAfter)
	if !base.Missing(at) {
		t.Fatal("not deployed an hour after CI passed, deploys normally follow: want the alert")
	}
	for name, c := range map[string]struct {
		f   Fact
		now time.Time
	}{
		"too soon":         {base, at.Add(-time.Second)},
		"deployed":         {func() Fact { f := base; f.Deployed = true; return f }(), at},
		"already given":    {func() Fact { f := base; f.Alerted = true; return f }(), at},
		"CI not passed":    {func() Fact { f := base; f.CIPassed = time.Time{}; return f }(), at},
		"never deploys":    {func() Fact { f := base; f.LastDeploy = time.Time{}; return f }(), at},
		"no deploy lately": {func() Fact { f := base; f.LastDeploy = at.Add(-NormallyWithin - time.Second); return f }(), at},
		"no commit":        {Fact{CIPassed: t0, LastDeploy: t0}, at},
	} {
		if c.f.Missing(c.now) {
			t.Errorf("%s: no alert wanted", name)
		}
	}
}

// Check reads CI until it passed and deploys until the commit is deployed,
// for WatchFor; a repository that never deployed is read once per commit.
func TestCheck(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := &fakeHost{}
	f := Moved(Fact{}, "acme/app", "main", "abc", "deploy.yml", t0)
	f, err := Check(ctx, h, f, t0)
	if err != nil || h.ciN != 1 || h.deployN != 1 || h.gotWorkflow != "deploy.yml" || !f.Checked.Equal(t0) {
		t.Fatalf("first read: %+v %v (ci %d, deploys %d)", f, err, h.ciN, h.deployN)
	}
	// Nothing deployed ever, CI still running: both are read again (the
	// commit's own deploy may come once CI passed).
	f, _ = Check(ctx, h, f, t0.Add(10*time.Minute))
	if h.ciN != 2 || h.deployN != 2 {
		t.Fatalf("never deployed, CI running: ci %d, deploys %d", h.ciN, h.deployN)
	}
	// CI passed, still nothing deployed ever: deploys are read until
	// MissingAfter after that, then no more.
	h.passed = t0.Add(15 * time.Minute)
	f, _ = Check(ctx, h, f, t0.Add(20*time.Minute))
	f, _ = Check(ctx, h, f, h.passed.Add(MissingAfter))
	if h.ciN != 3 || h.deployN != 4 {
		t.Fatalf("never deployed, CI passed: ci %d, deploys %d", h.ciN, h.deployN)
	}
	f, _ = Check(ctx, h, f, h.passed.Add(MissingAfter+10*time.Minute))
	if h.ciN != 3 || h.deployN != 4 {
		t.Fatalf("never deployed, an hour after CI passed: ci %d, deploys %d", h.ciN, h.deployN)
	}
	h.passed = time.Time{}
	// CI passed and an older deploy seen on the next commit.
	h.passed = t0.Add(20 * time.Minute)
	h.seen = []Seen{{Commit: "old", At: t0.Add(-time.Hour), Done: true, OK: true}}
	f = Moved(f, "acme/app", "main", "def", "deploy.yml", t0.Add(20*time.Minute))
	f, _ = Check(ctx, h, f, t0.Add(20*time.Minute))
	if !f.CIPassed.Equal(h.passed) || f.Deployed || !f.LastDeploy.Equal(t0.Add(-time.Hour)) {
		t.Fatalf("CI passed, not deployed: %+v", f)
	}
	// CI isn't read again once it passed; deploys are until deployed.
	ci, dep := h.ciN, h.deployN
	h.seen = append([]Seen{{Commit: "def", At: t0.Add(30 * time.Minute), Done: true, OK: true}}, h.seen...)
	f, _ = Check(ctx, h, f, t0.Add(30*time.Minute))
	if h.ciN != ci || h.deployN != dep+1 || !f.Deployed {
		t.Fatalf("deployed: %+v (ci %d, deploys %d)", f, h.ciN, h.deployN)
	}
	// Deployed: nothing more to read.
	f2, _ := Check(ctx, h, f, t0.Add(40*time.Minute))
	if h.deployN != dep+1 || f2 != f {
		t.Fatalf("read after deployed: %d", h.deployN)
	}
	// Past WatchFor nothing is read for the commit.
	g := Moved(Fact{}, "acme/app", "main", "x", "", t0)
	g.Checked = t0
	g.LastDeploy = t0
	if ci, dep := g.Due(t0.Add(WatchFor + time.Second)); ci || dep {
		t.Fatal("read past WatchFor")
	}
	// A read that fails leaves the fact as it was (not Checked).
	h.err = errors.New("boom")
	g2 := Moved(Fact{}, "acme/app", "main", "y", "", t0)
	if got, err := Check(ctx, h, g2, t0); err == nil || got != g2 {
		t.Fatalf("failed read: %+v %v", got, err)
	}
}

// #2895 review: a deployer that names the commit (not the branch) has no
// earlier deploy seen; its deploy of the newest commit shows up only after
// the first read, and is still read then.
func TestCheckLateFirstDeploy(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := &fakeHost{}
	f := Moved(Fact{}, "acme/app", "main", "abc", "", t0)
	f, _ = Check(ctx, h, f, t0) // before CI passed and before any deploy
	h.passed = t0.Add(10 * time.Minute)
	f, _ = Check(ctx, h, f, t0.Add(10*time.Minute))
	h.seen = []Seen{{Commit: "abc", At: t0.Add(25 * time.Minute), Done: true, OK: true, Environment: "production"}}
	f, _ = Check(ctx, h, f, t0.Add(30*time.Minute))
	if !f.Deployed || !f.LastDeploy.Equal(t0.Add(25*time.Minute)) || f.Environment != "production" {
		t.Fatalf("late first deploy not read: %+v", f)
	}
	// The next commit has a deploy seen, so its deploys are read all day.
	g := Moved(f, "acme/app", "main", "def", "", t0.Add(time.Hour))
	if !g.LastDeploy.Equal(f.LastDeploy) {
		t.Fatalf("next commit lost the deploy seen: %+v", g)
	}
}

// #2895 review: CI passed late in the watch window and the commit deployed
// after it closed: deploys are still read, so no alert on a stale "not
// deployed"; and a fact nobody read for a while doesn't alert.
func TestMissingLateInWindow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := &fakeHost{passed: t0.Add(23*time.Hour + 30*time.Minute), seen: []Seen{{Commit: "old", At: t0.Add(-time.Hour), Done: true, OK: true}}}
	f := Moved(Fact{}, "acme/app", "main", "abc", "", t0)
	f, _ = Check(ctx, h, f, t0)
	f, _ = Check(ctx, h, f, t0.Add(23*time.Hour+40*time.Minute))
	if !f.CIPassed.Equal(h.passed) {
		t.Fatalf("CI not read: %+v", f)
	}
	h.seen = append([]Seen{{Commit: "abc", At: t0.Add(24*time.Hour + 10*time.Minute), Done: true, OK: true}}, h.seen...)
	at := t0.Add(24*time.Hour + 30*time.Minute)
	f, _ = Check(ctx, h, f, at)
	if !f.Deployed || f.Missing(at) {
		t.Fatalf("deployed after the window: %+v (missing %v)", f, f.Missing(at))
	}
	// Not deployed, read in time: the alert comes; long after, a stale
	// fact gives none.
	stale := Fact{Commit: "abc", First: t0, CIPassed: t0.Add(23*time.Hour + 30*time.Minute), LastDeploy: t0, Checked: t0}
	if !stale.Missing(t0.Add(24*time.Hour + 30*time.Minute)) {
		t.Fatal("not deployed an hour after CI passed, still watched: want the alert")
	}
	if stale.Missing(stale.CIPassed.Add(ApartAfter + MissingAfter + time.Second)) {
		t.Fatal("alert from a fact no longer read")
	}
}

// CI passed when every result finished and passed: at the newest finish.
func TestPassedAt(t *testing.T) {
	t.Parallel()
	ok := func(m int) Result { return Result{Done: true, OK: true, At: t0.Add(time.Duration(m) * time.Minute)} }
	if got := PassedAt([]Result{ok(1), ok(5), ok(3)}); !got.Equal(t0.Add(5 * time.Minute)) {
		t.Fatalf("all passed: %v", got)
	}
	for name, rs := range map[string][]Result{
		"none":          nil,
		"one running":   {ok(1), {Done: false, At: t0}},
		"one failed":    {ok(1), {Done: true, OK: false, At: t0}},
		"no time known": {{Done: true, OK: true}},
	} {
		if got := PassedAt(rs); !got.IsZero() {
			t.Errorf("%s: %v, want not passed", name, got)
		}
	}
}

// timedHost is a host whose deploys a timer or a person starts (apart).
type timedHost struct {
	fakeHost
	apart  bool
	startN int
	sErr   error
}

func (h *timedHost) StartedApart(context.Context, string, string, string) (bool, error) {
	h.startN++
	return h.apart, h.sErr
}

// #1265: an hour after CI passed, a deploy of the commit that is running
// holds the alert back, for at most MissingAfter; where deploys start apart
// from the push, so does the wait for the next one, until one failed or went
// by without the commit, or ApartAfter passed.
func TestMissingWaitsForTheDeploy(t *testing.T) {
	t.Parallel()
	at := t0.Add(MissingAfter)
	old := Seen{Commit: "old", At: t0.Add(-2 * time.Minute), Done: true, OK: true, Environment: "production"}
	head := func(ago time.Duration, done bool) Seen {
		return Seen{Commit: "ABC", At: at.Add(-ago), Done: done, Environment: "production"}
	}
	for name, c := range map[string]struct {
		seen   []Seen
		apart  bool
		now    time.Time
		want   bool
		starts int
	}{
		"follows the push, none came":        {[]Seen{old}, false, at, true, 1},
		"follows the push, running":          {[]Seen{head(5*time.Minute, false), old}, false, at, false, 0},
		"follows the push, runs for an hour": {[]Seen{head(MissingAfter, false), old}, false, at, true, 0},
		"follows the push, failed":           {[]Seen{head(5*time.Minute, true), old}, false, at, true, 0},
		"failed, then started again":         {[]Seen{head(time.Minute, false), head(20*time.Minute, true), old}, false, at, false, 0},
		"an older one has no result read":    {[]Seen{head(time.Minute, true), head(20*time.Minute, false), old}, false, at, true, 0},
		"set times, none came yet":           {[]Seen{old}, true, at, false, 1},
		"set times, running":                 {[]Seen{head(5*time.Minute, false), old}, true, at, false, 0},
		"set times, failed":                  {[]Seen{head(5*time.Minute, true), old}, true, at, true, 0},
		"set times, went by without it":      {[]Seen{{Commit: "old", At: t0.Add(time.Minute)}, old}, true, at, true, 0},
		"set times, just before a day":       {[]Seen{old}, true, t0.Add(ApartAfter - time.Second), false, 1},
		"set times, none came in a day":      {[]Seen{old}, true, t0.Add(ApartAfter), true, 0},
		"too soon to ask how deploys start":  {[]Seen{old}, true, at.Add(-time.Second), false, 0},
	} {
		h := &timedHost{apart: c.apart, fakeHost: fakeHost{passed: t0, seen: c.seen}}
		// First seen a while before its CI passed: still watched a day later.
		f := Fact{Repo: "acme/app", Branch: "main", Commit: "abc", First: t0.Add(-2 * time.Hour), CIPassed: t0, LastDeploy: old.At}
		f, err := Check(context.Background(), h, f, c.now)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := f.Missing(c.now); got != c.want || h.startN != c.starts {
			t.Errorf("%s: missing %v, want %v (asked how deploys start %d times, want %d)", name, got, c.want, h.startN, c.starts)
		}
	}
}

// #1265: a hold isn't kept for the next check, and a read of how deploys
// start that fails is an error, so the next round asks again.
func TestHoldIsReadEachTime(t *testing.T) {
	t.Parallel()
	ctx, at := context.Background(), t0.Add(MissingAfter)
	h := &timedHost{fakeHost: fakeHost{seen: []Seen{{Commit: "abc", At: at.Add(-time.Minute)}}}}
	f := Fact{Repo: "acme/app", Branch: "main", Commit: "abc", First: t0, CIPassed: t0, LastDeploy: t0.Add(-time.Hour)}
	f, _ = Check(ctx, h, f, at)
	if f.Missing(at) {
		t.Fatal("alert while the deploy runs")
	}
	at = at.Add(10 * time.Minute)
	h.seen[0].Done = true // it failed
	f, _ = Check(ctx, h, f, at)
	if !f.Missing(at) {
		t.Fatal("no alert once the deploy failed")
	}
	h.seen, h.sErr = nil, errors.New("boom")
	if _, err := Check(ctx, h, f, at); err == nil {
		t.Fatal("a failed read of how deploys start was taken as an answer")
	}
}

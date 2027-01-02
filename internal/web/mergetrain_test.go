package web

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/codehost/codehosttest"
	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/mergequeue"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

// memTrains keeps merge trains in memory, as the database does: one
// running per repository, numbers going up, and a move only from the
// state it is in.
type memTrains struct {
	mu    sync.Mutex
	next  int
	run   *store.MergeTrain
	ended []string // "#n why"
	red   []string // "pr@head" of red trains
	left  []store.MergeTrainLeft
	// started is when each train started, for a part's SplitStarted.
	started map[int]time.Time
}

// startLocked starts running train r, numbered next, at at; m.mu is held.
func (m *memTrains) startLocked(r store.MergeTrain, at time.Time) int {
	m.next++
	r.Number, r.State, r.Started, r.Updated = m.next, store.MergeTrainBuilding, at, at
	if m.started == nil {
		m.started = map[int]time.Time{}
	}
	m.run, m.started[m.next] = &r, at
	return m.next
}

func (m *memTrains) StartMergeTrain(_ context.Context, _ string, at, _ time.Time) (int, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.run != nil {
		return 0, false, nil
	}
	return m.startLocked(store.MergeTrain{}, at), true, nil
}

func (m *memTrains) SaveMergeTrain(_ context.Context, _ string, t store.MergeTrain, at time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.run == nil || m.run.Number != t.Number {
		return store.ErrMergeTrainEnded
	}
	if !m.holdsLocked(t.If) {
		return store.ErrMergeTrainMoved
	}
	t.Updated, t.If = at, nil
	m.run = &t
	return nil
}

// holdsLocked says whether the running train is as guard g says (always
// when g is nil), as the database's guarded saves check; m.mu is held.
func (m *memTrains) holdsLocked(g *store.MergeTrainIf) bool {
	if g == nil {
		return true
	}
	saved, _ := json.Marshal(m.run.Halves)
	want, _ := json.Marshal(g.Halves)
	if len(m.run.Halves) == 0 && len(g.Halves) == 0 {
		saved, want = nil, nil
	}
	return m.run.State == g.State && string(saved) == string(want)
}

func (m *memTrains) MergeTrainRunning(context.Context, string) (store.MergeTrain, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.run == nil {
		return store.MergeTrain{}, false, nil
	}
	t := *m.run
	t.SplitStarted = m.started[t.SplitOf]
	return t, true, nil
}

func (m *memTrains) MoveMergeTrain(_ context.Context, _ string, n int, from, to string, _ time.Time) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.run == nil || m.run.Number != n || m.run.State != from {
		return false, nil
	}
	m.run.State = to
	return true, nil
}

func (m *memTrains) EndMergeTrain(_ context.Context, _ string, n int, why string, _ time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.endLocked(n, why)
	return nil
}

func (m *memTrains) NextMergeTrain(_ context.Context, _ string, n int, why string, next store.MergeTrain, at time.Time) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.run == nil || m.run.Number != n {
		return 0, store.ErrMergeTrainEnded
	}
	if !m.holdsLocked(next.If) {
		return 0, store.ErrMergeTrainMoved
	}
	m.endLocked(n, why)
	next.Pulls, next.If = nil, nil
	return m.startLocked(next, at), nil
}

// endLocked ends running train n with why; m.mu is held.
func (m *memTrains) endLocked(n int, why string) {
	if m.run != nil && m.run.Number == n {
		if why == "red" {
			for _, p := range m.run.Pulls {
				m.red = append(m.red, itoa(p.PR)+"@"+p.Head)
			}
		}
		m.run = nil
		m.ended = append(m.ended, "#"+itoa(n)+" "+why)
	}
}

func (m *memTrains) MergeTrainFailed(_ context.Context, _ string, pr int, head string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Contains(m.red, itoa(pr)+"@"+head), nil
}

func (m *memTrains) SaveMergeTrainLeft(_ context.Context, _ string, l store.MergeTrainLeft, _ time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.left = slices.DeleteFunc(m.left, func(x store.MergeTrainLeft) bool { return x.PR == l.PR })
	m.left = append([]store.MergeTrainLeft{l}, m.left...)
	return nil
}

func (m *memTrains) MergeTrainLeftOut(_ context.Context, _ string, since time.Time) ([]store.MergeTrainLeft, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []store.MergeTrainLeft
	for _, l := range m.left {
		if !l.At.Before(since) {
			out = append(out, l)
		}
	}
	return out, nil
}

func (m *memTrains) endedWhy() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.ended)
}

// trainOpsFake is the base branch and CI of acme/app on a made-up host:
// land merges the change at exactly its head and moves the base branch to
// the train's commit after it (a clean merge holds the same files), unless
// moveAt names the pull request after whose merge something else lands.
type trainOpsFake struct {
	mu      sync.Mutex
	f       *codehosttest.Fake
	on      bool
	base    string
	ciState string
	moveAt  int
	refuse  map[int]error
	landed  []int
	ciReads int
	// ciErr, when set, is what every read of CI answers (the code host's
	// limit ran out, say).
	ciErr error
	// breaks are the pull requests whose head makes CI red on any train
	// branch that holds it (then ciState doesn't count); flaky are the
	// ones that do so only their first flaky[pr] runs.
	breaks map[int]bool
	flaky  map[int]int
	halt   bool
	// alias, when set, gives the base branch a full SHA after each merge,
	// standing for the train commit it holds the files of (aliasHost).
	alias map[string]string
	// lander, when set, merges instead of the made-up host (the server's
	// own landPull, against the GitHub fake).
	lander func(context.Context, mergequeue.TrainPull) error
}

func (o *trainOpsFake) allowed(context.Context, string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.on
}

func (o *trainOpsFake) baseHead(context.Context, string, string) (string, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.base, nil
}

func (o *trainOpsFake) ci(_ context.Context, _, _, sha string) (string, string, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.ciReads++
	if o.ciErr != nil {
		return "", "", o.ciErr
	}
	if len(o.breaks) == 0 && len(o.flaky) == 0 {
		failed := ""
		if o.ciState == github.ChecksFailing {
			failed = "test"
		}
		return o.ciState, failed, nil
	}
	// The train branch whose head is sha, and the heads merged into it.
	for n := 1; n <= 100; n++ {
		head, merged, ok := o.f.Branch("r1", mergequeue.TrainBranch(n))
		if !ok || head != sha {
			continue
		}
		for pr := range o.breaks {
			if slices.Contains(merged, trainSHA(itoa(pr))) {
				return github.ChecksFailing, "test", nil
			}
		}
		for pr, left := range o.flaky {
			if left > 0 && slices.Contains(merged, trainSHA(itoa(pr))) {
				o.flaky[pr]--
				return github.ChecksFailing, "test", nil
			}
		}
		return github.ChecksPassing, "", nil
	}
	return github.ChecksPending, "", nil
}

func (o *trainOpsFake) halted(context.Context, string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.halt
}

func (o *trainOpsFake) land(ctx context.Context, _ string, p mergequeue.TrainPull) error {
	o.mu.Lock()
	lander := o.lander
	o.mu.Unlock()
	if lander != nil {
		if err := lander(ctx, p); err != nil {
			return err
		}
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if err := o.refuse[p.Number]; err != nil {
		return err
	}
	if lander != nil {
		// Merged on the GitHub fake: the base branch is the train's commit.
	} else if err := o.f.Merge(ctx, "r1", p.Number, p.Head); err != nil {
		return err
	}
	o.landed = append(o.landed, p.Number)
	o.base = p.After
	if o.alias != nil {
		// A full SHA for the base branch, as a real host has, holding the
		// train's files after p (aliasHost).
		full := trainSHA("a1" + itoa(len(o.alias)))
		o.alias[full] = p.After
		o.base = full
	}
	if p.Number == o.moveAt {
		o.base = trainSHA("e15e")
	}
	return nil
}

func (o *trainOpsFake) size(string) int { return 6 }

func (o *trainOpsFake) got() (landed []int, base string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.landed), o.base
}

// trainSHA is a made-up full SHA ending in s.
func trainSHA(s string) string { return strings.Repeat("0", 40-len(s)) + s }

// trainSite is checkSite with merge trains on for acme/app: its trains
// saved in memory, its branch calls on a made-up host with open pull
// requests #1, #2 and #3 (each touching its own file), and its base
// branch and CI from ops.
func trainSite(t *testing.T) (*Server, *trainOpsFake, *memTrains, *codehosttest.Fake) {
	t.Helper()
	app, _ := checkSite(t, "", "")
	f := codehosttest.NewFake()
	f.AddRepo("r1", "acme/app")
	for _, n := range []int{1, 2, 3} {
		f.AddChange("r1", n, trainSHA(itoa(n)), codehost.Files{Paths: []string{"f" + itoa(n)}})
	}
	ops := &trainOpsFake{f: f, on: true, base: trainSHA("ba5e"), ciState: github.ChecksPending}
	mem := &memTrains{}
	st := app.train()
	st.ops, st.store, st.host, st.ciDelay = ops, mem, f, 0
	return app, ops, mem, f
}

// ready marks pull requests ready for a train, on their heads.
func ready(app *Server, prs ...int) {
	for _, n := range prs {
		app.trainJoin(context.Background(), mergeAnswer{Repo: "acme/app", PR: n, Head: trainSHA(itoa(n)), base: "main"})
	}
}

// trainCIEvent is CI finishing on train n's branch.
func trainCIEvent(t *testing.T, app *Server, n int) {
	t.Helper()
	var p webhookPayload
	body := `{"action":"completed","repository":{"full_name":"acme/app"},"check_suite":{"head_branch":"mergepace/train/` + itoa(n) + `","head_sha":"` + trainSHA("7") + `"}}`
	if err := json.Unmarshal([]byte(body), &p); err != nil {
		t.Fatal(err)
	}
	app.noteMergeQueue(context.Background(), "check_suite", &p)
}

func running(t *testing.T, mem *memTrains) store.MergeTrain {
	t.Helper()
	r, ok, _ := mem.MergeTrainRunning(context.Background(), "acme/app")
	if !ok {
		t.Fatal("no train runs")
	}
	return r
}

// One pull request ready builds nothing; two build a train, and a third
// waits for the next one. The train is saved with each head and the
// train's head after it.
func TestTrainBuildsFromTwoReady(t *testing.T) {
	t.Parallel()
	app, _, mem, f := trainSite(t)
	ready(app, 1)
	if _, ok, _ := mem.MergeTrainRunning(context.Background(), "acme/app"); ok {
		t.Fatal("a train of one was built")
	}
	ready(app, 2, 3)
	r := running(t, mem)
	if r.State != store.MergeTrainTesting || r.Branch != "mergepace/train/1" || r.Base != trainSHA("ba5e") || len(r.Pulls) != 2 {
		t.Fatalf("train %+v", r)
	}
	head, merged, ok := f.Branch("r1", r.Branch)
	if !ok || head != r.Head || r.Pulls[1].After != head || !slices.Equal(merged, []string{trainSHA("1"), trainSHA("2")}) {
		t.Fatalf("branch %q %v %v; train %+v", head, merged, ok, r)
	}
}

// A green train of three merges all three, in train order, at exactly
// their heads; main then holds the train's files, the train ends and its
// branch is deleted.
func TestTrainGreenMergesAll(t *testing.T) {
	t.Parallel()
	app, ops, mem, f := trainSite(t)
	st := app.train()
	st.mu.Lock()
	for _, n := range []int{1, 2, 3} {
		st.marks.Put(checkKey("acme/app", n), trainMark{head: trainSHA(itoa(n)), ready: app.Now()})
	}
	st.mu.Unlock()
	if !app.trainBuild(context.Background(), "acme/app", "main") {
		t.Fatal("no train built")
	}
	r := running(t, mem)
	if len(r.Pulls) != 3 {
		t.Fatalf("train of %d", len(r.Pulls))
	}

	// Still running: nothing merges.
	trainCIEvent(t, app, 1)
	if landed, _ := ops.got(); len(landed) != 0 {
		t.Fatalf("merged %v before CI finished", landed)
	}

	ops.mu.Lock()
	ops.ciState = github.ChecksPassing
	ops.mu.Unlock()
	trainCIEvent(t, app, 1)
	landed, base := ops.got()
	if !slices.Equal(landed, []int{1, 2, 3}) {
		t.Fatalf("merged %v, want 1, 2, 3", landed)
	}
	if same, err := f.SameTree(context.Background(), "r1", base, r.Head); !same || err != nil {
		t.Errorf("main (%s) doesn't hold the train's files (%s): %v", base, r.Head, err)
	}
	if _, _, ok := f.Branch("r1", r.Branch); ok {
		t.Error("the train's branch is still there")
	}
	if got := mem.endedWhy(); !slices.Equal(got, []string{"#1 landed"}) {
		t.Errorf("ended %v", got)
	}
	// Another event on the ended train does nothing.
	trainCIEvent(t, app, 1)
	if landed, _ := ops.got(); len(landed) != 3 {
		t.Errorf("merged again: %v", landed)
	}
}

// Main moved by something else in the middle: the train stops after the
// pull request merged, ends, and the ones left are checked again to build
// a new train.
func TestTrainStopsWhenMainMoves(t *testing.T) {
	t.Parallel()
	app, ops, mem, f := trainSite(t)
	ops.moveAt = 1
	ops.ciState = github.ChecksPassing
	ready(app, 1, 2)
	r := running(t, mem)
	clear(app.queue().due)
	trainCIEvent(t, app, r.Number)
	if landed, _ := ops.got(); !slices.Equal(landed, []int{1}) {
		t.Fatalf("merged %v, want only #1", landed)
	}
	if got := mem.endedWhy(); !slices.Equal(got, []string{"#1 moved"}) {
		t.Errorf("ended %v", got)
	}
	if _, _, ok := f.Branch("r1", r.Branch); ok {
		t.Error("the train's branch is still there")
	}
	if q := queuedPRs(app); !q[2] || q[1] {
		t.Errorf("checked again: %v, want #2 only", q)
	}
	if got := app.trainReady("acme/app", app.Now()); len(got) != 0 {
		t.Errorf("still ready without a new check: %v", got)
	}
}

// A new push on a pull request in the train takes it out: the train ends
// before anything merges, its branch goes, and the others are checked
// again. Changes asked do the same.
func TestTrainNewPushTakesItOut(t *testing.T) {
	t.Parallel()
	app, ops, mem, f := trainSite(t)
	ready(app, 1, 2, 3)
	r := running(t, mem)
	clear(app.queue().due)
	var p webhookPayload
	body := `{"action":"synchronize","repository":{"full_name":"acme/app"},"pull_request":{"number":2,"state":"open","head":{"sha":"` + trainSHA("22") + `"}}}`
	if err := json.Unmarshal([]byte(body), &p); err != nil {
		t.Fatal(err)
	}
	app.noteMergeQueue(context.Background(), "pull_request", &p)
	if got := mem.endedWhy(); !slices.Equal(got, []string{"#1 out"}) {
		t.Fatalf("ended %v", got)
	}
	if _, _, ok := f.Branch("r1", r.Branch); ok {
		t.Error("the train's branch is still there")
	}
	if q := queuedPRs(app); !q[1] || q[2] {
		t.Errorf("checked again: %v, want #1", q)
	}
	ops.mu.Lock()
	ops.ciState = github.ChecksPassing
	ops.mu.Unlock()
	trainCIEvent(t, app, r.Number)
	if landed, _ := ops.got(); len(landed) != 0 {
		t.Fatalf("an ended train merged %v", landed)
	}

	// Changes asked on a pull request in a new train, whose CI still runs,
	// end it too.
	ops.mu.Lock()
	ops.ciState = github.ChecksPending
	ops.mu.Unlock()
	ready(app, 1, 3)
	r = running(t, mem)
	body = `{"action":"submitted","repository":{"full_name":"acme/app"},"review":{"state":"changes_requested"},"pull_request":{"number":3,"state":"open","head":{"sha":"` + trainSHA("3") + `"}}}`
	p = webhookPayload{}
	if err := json.Unmarshal([]byte(body), &p); err != nil {
		t.Fatal(err)
	}
	app.forgetTrainKnown("acme/app")
	app.noteMergeQueue(context.Background(), "pull_request_review", &p)
	if got := mem.endedWhy(); len(got) != 2 || got[1] != "#"+itoa(r.Number)+" out" {
		t.Fatalf("ended %v after changes asked", got)
	}
}

// A red train merges nothing, and nor do its halves while they are red:
// each ends and its branch goes. Down to one pull request tested twice,
// each is blamed: they merge on their own again, never joining another
// train on those heads.
func TestTrainRedMergesNothing(t *testing.T) {
	t.Parallel()
	app, ops, mem, f := trainSite(t)
	ops.ciState = github.ChecksFailing
	ready(app, 1, 2)
	r := running(t, mem)
	for i := 0; i < 10; i++ {
		cur, ok, _ := mem.MergeTrainRunning(context.Background(), "acme/app")
		if !ok {
			break
		}
		trainCIEvent(t, app, cur.Number)
	}
	if landed, _ := ops.got(); len(landed) != 0 {
		t.Fatalf("a red train merged %v", landed)
	}
	// #1 alone, again, then #2 alone, again.
	if got := mem.endedWhy(); !slices.Equal(got, []string{"#1 split", "#2 split", "#3 red", "#4 split", "#5 red"}) {
		t.Errorf("ended %v", got)
	}
	if _, _, ok := f.Branch("r1", r.Branch); ok {
		t.Error("the train's branch is still there")
	}
	ans := mergeAnswer{Repo: "acme/app", PR: 1, Head: trainSHA("1"), wasAllowed: true, brake: "Waiting: the base branch moved"}
	app.trainNoteHeld("acme/app", 1, ans.Head, ans.brake)
	if app.trainCandidate(context.Background(), ans) {
		t.Error("a pull request from a red train joins a train again on the same head")
	}
	ready(app, 1, 2)
	if _, ok, _ := mem.MergeTrainRunning(context.Background(), "acme/app"); ok {
		t.Error("a new train was built from the red train's heads")
	}

	// Saved: after a restart (a server with nothing in memory) they don't
	// join a train on those heads either.
	again, _ := checkSite(t, "", "")
	st := again.train()
	st.ops, st.store, st.host, st.ciDelay = ops, mem, f, 0
	ready(again, 1, 2)
	if got := again.trainReady("acme/app", again.Now()); len(got) != 0 {
		t.Errorf("ready after a restart: %v", got)
	}
}

// A train nobody heard from for hours (its CI never reported) ends
// unmerged at the next read: its branch goes and its pull requests are
// checked again, so a lost event never keeps trains off.
func TestTrainStaleEnds(t *testing.T) {
	t.Parallel()
	app, ops, mem, f := trainSite(t)
	ready(app, 1, 2)
	r := running(t, mem)
	clear(app.queue().due)
	later := time.Now().Add(trainStaleFor + time.Minute)
	app.Now = func() time.Time { return later }
	ready(app, 3)
	if got := mem.endedWhy(); !slices.Equal(got, []string{"#1 stale"}) {
		t.Fatalf("ended %v", got)
	}
	if _, _, ok := f.Branch("r1", r.Branch); ok {
		t.Error("the stale train's branch is still there")
	}
	if q := queuedPRs(app); !q[1] || !q[2] {
		t.Errorf("checked again: %v, want #1 and #2", q)
	}
	if landed, _ := ops.got(); len(landed) != 0 {
		t.Errorf("a stale train merged %v", landed)
	}
}

// Trains turned off while one runs: its CI finishing merges nothing.
func TestTrainOffMergesNothing(t *testing.T) {
	t.Parallel()
	app, ops, mem, _ := trainSite(t)
	ops.ciState = github.ChecksPassing
	ready(app, 1, 2)
	trainsOff(t, app)
	trainCIEvent(t, app, 1)
	if landed, _ := ops.got(); len(landed) != 0 {
		t.Fatalf("merged %v with trains off", landed)
	}
	if got := mem.endedWhy(); !slices.Equal(got, []string{"#1 off"}) {
		t.Errorf("ended %v", got)
	}
}

// A pull request that doesn't merge in a green train stops the rest.
func TestTrainHeldPullStopsTheRest(t *testing.T) {
	t.Parallel()
	app, ops, mem, _ := trainSite(t)
	ops.ciState = github.ChecksPassing
	ops.refuse = map[int]error{1: errTrainMainRed}
	ready(app, 1, 2)
	trainCIEvent(t, app, 1)
	if landed, _ := ops.got(); len(landed) != 0 {
		t.Fatalf("merged %v after #1 was held", landed)
	}
	if got := mem.endedWhy(); !slices.Equal(got, []string{"#1 held"}) {
		t.Errorf("ended %v", got)
	}
}

// Only a pull request the fresh-base rule held on its head, allowed by the
// merge rules before that, joins a train, and only while trains may run.
func TestTrainCandidate(t *testing.T) {
	t.Parallel()
	app, ops, _, _ := trainSite(t)
	ctx := context.Background()
	ans := mergeAnswer{Repo: "acme/app", PR: 1, Head: trainSHA("1"), wasAllowed: true, brake: "Waiting: the base branch moved"}
	if app.trainCandidate(ctx, ans) {
		t.Fatal("a candidate without the fresh-base hold")
	}
	app.trainNoteHeld("acme/app", 1, ans.Head, ans.brake)
	if !app.trainCandidate(ctx, ans) {
		t.Fatal("not a candidate after the fresh-base hold")
	}
	for name, change := range map[string]func(a *mergeAnswer){
		"another hold":    func(a *mergeAnswer) { a.brake = "Waiting: tests are failing on main" },
		"another head":    func(a *mergeAnswer) { a.Head = trainSHA("11") },
		"not allowed":     func(a *mergeAnswer) { a.wasAllowed = false },
		"allowed already": func(a *mergeAnswer) { a.Allowed = true },
		"shared unknown":  func(a *mergeAnswer) { a.sharedHeld = true },
	} {
		a := ans
		change(&a)
		if app.trainCandidate(ctx, a) {
			t.Errorf("%s: a candidate", name)
		}
	}
	app.trainNoteHeld("acme/app", 1, ans.Head, "")
	if app.trainCandidate(ctx, ans) {
		t.Error("still a candidate once the fresh-base rule let it through")
	}
	app.trainNoteHeld("acme/app", 1, ans.Head, ans.brake)
	ops.mu.Lock()
	ops.on = false
	ops.mu.Unlock()
	if app.trainCandidate(ctx, ans) {
		t.Error("a candidate while trains are off")
	}
	app.train().store = nil // nowhere to save a train (MergeHolds has none here)
	ops.mu.Lock()
	ops.on = true
	ops.mu.Unlock()
	if app.trainCandidate(ctx, ans) {
		t.Error("a candidate with nowhere to save a train")
	}
}

// Pull requests in the running train get no branch update and don't take
// the "next to merge" slot; outside a train the slot is as before.
func TestTrainPullsGetNoCatchUp(t *testing.T) {
	t.Parallel()
	app, _, _, _ := trainSite(t)
	ready(app, 1, 2)
	wants := []catchUpPull{{pr: 1, head: trainSHA("1"), since: app.Now().Add(-time.Hour)}, {pr: 9, head: trainSHA("9"), since: app.Now()}}
	if ok, why := app.mayCatchUp("acme/app", 1, wants); ok || why != "Being tested together with others (group #1)" {
		t.Fatalf("#1 in the train: %v %q", ok, why)
	}
	if ok, why := app.mayCatchUp("acme/app", 9, wants); !ok {
		t.Fatalf("#9 outside the train waits: %q", why)
	}

	// Trains off: #1 is brought up to date as before.
	other, _ := checkSite(t, "", "")
	ops2 := &trainOpsFake{on: false}
	other.train().ops = ops2
	if ok, why := other.mayCatchUp("acme/app", 1, wants); !ok {
		t.Fatalf("outside a train #1 waits: %q", why)
	}
}

// Mergepace's own merge of a pull request the fresh-base rule held joins
// the train instead of merging alone; it merges nothing by itself.
func TestMergeAllowedJoinsTheTrain(t *testing.T) {
	t.Parallel()
	app, h := approvedSite(t, true)
	mem := &memTrains{}
	f := codehosttest.NewFake()
	f.AddRepo("r1", "acme/app")
	ops := &trainOpsFake{f: f, on: true, base: trainSHA("ba5e")}
	st := app.train()
	st.ops, st.store, st.host, st.ciDelay = ops, mem, f, 0
	ans := mergeAnswer{Repo: "acme/app", PR: 42, Head: "abc123", CI: "passing", base: "main", Decision: mergeAnswerAllowed(), byAgent: true, changesKnown: true, tasks: []string{"claude/x"}}
	ans.Allowed, ans.wasAllowed, ans.brake = false, true, "Waiting: the base branch moved"

	app.mergeAllowed(context.Background(), ans) // not marked by the fresh-base rule
	if got := app.trainReady("acme/app", app.Now()); len(got) != 0 {
		t.Fatalf("joined without the fresh-base hold: %v", got)
	}
	app.trainNoteHeld("acme/app", 42, "abc123", ans.brake)
	app.mergeAllowed(context.Background(), ans)
	if got := merges(h); len(got) != 0 {
		t.Fatalf("merged alone: %v", got)
	}
	if got := app.trainReady("acme/app", app.Now()); len(got) != 1 || got[0].Number != 42 || got[0].Head != "abc123" {
		t.Fatalf("ready %v, want #42 at its head", got)
	}

	// Paused: it doesn't join.
	other, _ := approvedSite(t, true)
	other.train().ops, other.train().store, other.train().host = ops, &memTrains{}, f
	other.trainNoteHeld("acme/app", 42, "abc123", ans.brake)
	if _, err := other.setPause("acme/app", "octo", time.Time{}, mayPause); err != nil {
		t.Fatal(err)
	}
	other.mergeAllowed(context.Background(), ans)
	if got := other.trainReady("acme/app", other.Now()); len(got) != 0 {
		t.Fatalf("joined while paused: %v", got)
	}
}

// A pull request in a green train merges only on exactly its head, through
// Mergepace's own holds: red main and the stop after a bad merge stop it.
func TestLandPull(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	app, h := approvedSite(t, true)
	if err := app.landPull(ctx, "acme/app", mergequeue.TrainPull{Number: 42, Head: "abc999", After: "x"}); !errors.Is(err, errTrainMoved) {
		t.Fatalf("another head: %v", err)
	}
	if got := merges(h); len(got) != 0 {
		t.Fatalf("merged another head: %v", got)
	}
	if err := app.landPull(ctx, "acme/app", mergequeue.TrainPull{Number: 42, Head: "abc123", After: "x"}); err != nil {
		t.Fatal(err)
	}
	if got := merges(h); !slices.Equal(got, []string{"PUT squash abc123"}) {
		t.Fatalf("merges %v", got)
	}

	red, hr := approvedSite(t, true)
	redMain(red)
	if err := red.landPull(ctx, "acme/app", mergequeue.TrainPull{Number: 42, Head: "abc123", After: "x"}); !errors.Is(err, errTrainMainRed) {
		t.Fatalf("main red: %v", err)
	}
	stopped, hs := approvedSite(t, true)
	breakAfter(stopped, true, 10*time.Minute, 10*time.Minute)
	stopped.forgetMerge("acme/app")
	if err := stopped.landPull(ctx, "acme/app", mergequeue.TrainPull{Number: 42, Head: "abc123", After: "x"}); err == nil {
		t.Fatal("merged after a bad merge")
	}
	if got := append(merges(hr), merges(hs)...); len(got) != 0 {
		t.Fatalf("merged %v", got)
	}
}

// requireCheck puts a gate in front of app's GitHub fake (h) that answers
// a merge of #42 as GitHub does when the repository requires the merge
// rules check: refused (405) unless the check last posted passed. head,
// when set, is the full SHA the fake's "abc123" goes by: requests name it
// and answers carry it, so a saved train (full SHAs only) can hold #42.
// refused counts the merges it refused.
func requireCheck(t *testing.T, app *Server, h *prHost, head string) (refused func() int) {
	t.Helper()
	var (
		mu sync.Mutex
		n  int
	)
	base, err := url.Parse(app.GitHub.BaseURL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(base)
	proxy.Transport = app.GitHub.HTTP.Transport
	if head != "" {
		proxy.ModifyResponse = func(r *http.Response) error {
			b, err := io.ReadAll(r.Body)
			r.Body.Close()
			if err != nil {
				return err
			}
			b = []byte(strings.ReplaceAll(string(b), "abc123", head))
			r.Body = io.NopCloser(strings.NewReader(string(b)))
			r.ContentLength = int64(len(b))
			r.Header.Set("Content-Length", strconv.Itoa(len(b)))
			return nil
		}
	}
	gate := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if head != "" {
			r.URL.Path = strings.ReplaceAll(r.URL.Path, head, "abc123")
			r.URL.RawPath = ""
			if r.Body != nil {
				b, _ := io.ReadAll(r.Body)
				b = []byte(strings.ReplaceAll(string(b), head, "abc123"))
				r.Body = io.NopCloser(strings.NewReader(string(b)))
				r.ContentLength = int64(len(b))
			}
		}
		if r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/pulls/42/merge") && !strings.Contains(lastPosted(h), " completed success ") {
			mu.Lock()
			n++
			mu.Unlock()
			http.Error(w, `{"message":"Required status check \"`+CheckName+`\" is in progress."}`, http.StatusMethodNotAllowed)
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	app.GitHub.BaseURL = gate.URL
	app.GitHub.HTTP = githubtest.HTTP(gate)
	return func() int {
		mu.Lock()
		defer mu.Unlock()
		return n
	}
}

// landingPull is #42 on head, as a landing train merges it.
func landingPull(head string) *mergequeue.TrainPull {
	return &mergequeue.TrainPull{Number: 42, Head: head, After: trainSHA("7")}
}

// Where the merge rules check is required, the pull request a landing
// train merges now gets its check green on exactly its head before
// Mergepace merges it (the fresh-base hold that put it in the train no
// longer holds it then). Otherwise, or when the check can't be posted, it
// isn't merged, and no merge is even tried.
func TestLandPullRequiredCheck(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	app, h := freshSite(t, "web/other.ts") // #42 changes web/app.ts
	refused := requireCheck(t, app, h, "")
	app.runCheck(ctx, "acme/app", 42, 0)
	if got := lastPosted(h); !strings.Contains(got, "in_progress") {
		t.Fatalf("before the train: check %q, want held by the fresh-base rule", got)
	}
	// Not what a train this copy lands merges now: held, and not tried.
	p := mergequeue.TrainPull{Number: 42, Head: "abc123", After: trainSHA("7")}
	if err := app.landPull(ctx, "acme/app", p); !errors.Is(err, errTrainCheck) {
		t.Fatalf("not landing: %v", err)
	}
	// Landing on another head: held too.
	app.trainLandingSet("acme/app", landingPull("abc999"))
	if err := app.landPull(ctx, "acme/app", p); !errors.Is(err, errTrainCheck) {
		t.Fatalf("landing another head: %v", err)
	}
	if got, n := merges(h), refused(); len(got) != 0 || n != 0 {
		t.Fatalf("merged %v, refused %d, while the check is held", got, n)
	}

	app.trainLandingSet("acme/app", landingPull("abc123"))
	if err := app.landPull(ctx, "acme/app", p); err != nil {
		t.Fatalf("landing: %v (check %q)", err, lastPosted(h))
	}
	if got := lastPosted(h); !strings.Contains(got, " completed success ") {
		t.Errorf("check %q, want it passed before the merge", got)
	}
	if got, n := merges(h), refused(); !slices.Equal(got, []string{"PUT squash abc123"}) || n != 0 {
		t.Fatalf("merges %v, refused %d", got, n)
	}

	// The landing ended: the fresh-base rule holds #42 again.
	app.trainLandingSet("acme/app", nil)
	if app.trainLandingPull("acme/app", 42, "abc123") {
		t.Fatal("still landing after it ended")
	}

	// The check can't be posted: nothing merges (fail closed).
	off, ho := freshSite(t, "web/other.ts")
	refusedOff := requireCheck(t, off, ho, "")
	ho.mu.Lock()
	ho.refuse = true
	ho.mu.Unlock()
	off.trainLandingSet("acme/app", landingPull("abc123"))
	if err := off.landPull(ctx, "acme/app", p); !errors.Is(err, errTrainCheck) {
		t.Fatalf("check refused: %v", err)
	}
	if got, n := merges(ho), refusedOff(); len(got) != 0 || n != 0 {
		t.Fatalf("merged %v, refused %d, without a passing check", got, n)
	}
}

// End to end: a green train's CI event lands it through the server's own
// landPull against the GitHub fake, where the merge rules check is
// required: #42's check goes green on its train head and it merges, once.
func TestTrainGreenLandsWithRequiredCheck(t *testing.T) {
	t.Parallel()
	head := "abc123" + strings.Repeat("0", 34)
	app, h := freshSite(t, "web/other.ts")
	refused := requireCheck(t, app, h, head)
	f := codehosttest.NewFake()
	f.AddRepo("r1", "acme/app")
	ops := &trainOpsFake{f: f, on: true, base: trainSHA("ba5e"), ciState: github.ChecksPassing}
	ops.lander = func(ctx context.Context, p mergequeue.TrainPull) error { return app.landPull(ctx, "acme/app", p) }
	mem := &memTrains{next: 1, run: &store.MergeTrain{
		Number: 1, State: store.MergeTrainTesting, Branch: "mergepace/train/1", BaseBranch: "main",
		Base: trainSHA("ba5e"), Head: trainSHA("7"),
		Pulls:   []store.MergeTrainPull{{PR: 42, Head: head, After: trainSHA("7")}},
		Started: app.Now(), Updated: app.Now(),
	}}
	st := app.train()
	st.ops, st.store, st.host, st.ciDelay = ops, mem, f, 0

	trainCIEvent(t, app, 1)
	if got, n := merges(h), refused(); !slices.Equal(got, []string{"PUT squash abc123"}) || n != 0 {
		t.Fatalf("merges %v, refused %d (check %q)", got, n, lastPosted(h))
	}
	if got := mem.endedWhy(); !slices.Equal(got, []string{"#1 landed"}) {
		t.Errorf("ended %v", got)
	}
	if app.trainLandingPull("acme/app", 42, head) {
		t.Error("still merging after the train ended")
	}
}

// A train whose CI run was stopped (cancelled, runner lost) isn't red: the
// same pull requests are tested again once, in a fresh train, and nobody is
// blamed. Stopped twice, the train ends and its pull requests merge on
// their own again.
func TestTrainStoppedTestsAgainOnce(t *testing.T) {
	t.Parallel()
	app, ops, mem, f := trainSite(t)
	ops.ciState = github.ChecksStopped
	ready(app, 1, 2)
	r := running(t, mem)
	trainCIEvent(t, app, r.Number)
	if got := mem.endedWhy(); !slices.Equal(got, []string{"#1 stopped"}) {
		t.Fatalf("ended %v, want the first train ended as stopped", got)
	}
	cur, ok, _ := mem.MergeTrainRunning(context.Background(), "acme/app")
	if !ok || cur.Number == r.Number {
		t.Fatalf("no fresh train after a stopped run: %+v %v", cur, ok)
	}
	if got := runningOf(cur).Numbers(); !slices.Equal(got, []int{1, 2}) {
		t.Fatalf("the fresh train tests %v, want the same #1 and #2 (not a split)", got)
	}
	if _, _, ok := f.Branch("r1", r.Branch); ok {
		t.Error("the stopped train's branch is still there")
	}

	// Stopped a second time: it ends, both go back to merging, no blame.
	clear(app.queue().due)
	trainCIEvent(t, app, cur.Number)
	if got := mem.endedWhy(); !slices.Equal(got, []string{"#1 stopped", "#" + itoa(cur.Number) + " stopped"}) {
		t.Fatalf("ended %v", got)
	}
	if landed, _ := ops.got(); len(landed) != 0 {
		t.Errorf("a stopped train merged %v", landed)
	}
}

// A stopped first try that then fails is an ordinary red train: it splits
// in halves, and nobody is blamed.
func TestTrainStoppedThenRed(t *testing.T) {
	t.Parallel()
	app, ops, mem, _ := trainSite(t)
	ops.ciState = github.ChecksStopped
	ready(app, 1, 2)
	r := running(t, mem)
	trainCIEvent(t, app, r.Number)
	cur, ok, _ := mem.MergeTrainRunning(context.Background(), "acme/app")
	if !ok {
		t.Fatal("no fresh train after a stopped run")
	}
	ops.mu.Lock()
	ops.ciState = github.ChecksFailing
	ops.mu.Unlock()
	trainCIEvent(t, app, cur.Number)
	again, ok, _ := mem.MergeTrainRunning(context.Background(), "acme/app")
	if !ok || again.Number == cur.Number {
		t.Fatalf("a failing run after a stop didn't split: %+v", again)
	}
	if got := runningOf(again).Numbers(); !slices.Equal(got, []int{1}) {
		t.Fatalf("the first half tests %v, want #1", got)
	}
	if got := mem.endedWhy(); !slices.Equal(got, []string{"#1 stopped", "#" + itoa(cur.Number) + " split"}) {
		t.Fatalf("ended %v, want a split", got)
	}
}

// Facts that can't be read (CI on train branches, the up-to-date rule) are
// no "off": a group whose tests passed keeps its run and lands.
func TestTrainUnreadFactsKeepThePassingRun(t *testing.T) {
	t.Parallel()
	app, ops, mem, _ := trainSite(t)
	ops.ciState = github.ChecksPassing
	ready(app, 1, 2)
	ops.mu.Lock()
	ops.on = false // TrainAllowed says no: its facts aren't read
	ops.mu.Unlock()
	trainCIEvent(t, app, 1)
	if landed, _ := ops.got(); !slices.Equal(landed, []int{1, 2}) {
		t.Fatalf("merged %v, want #1 and #2", landed)
	}
	if got := mem.endedWhy(); !slices.Equal(got, []string{"#1 landed"}) {
		t.Errorf("ended %v, want #1 landed", got)
	}
}

// deleteDownHost is a code host whose branch deletes fail while down is set.
type deleteDownHost struct {
	*codehosttest.Fake
	mu   sync.Mutex
	down bool
}

func (h *deleteDownHost) set(down bool) {
	h.mu.Lock()
	h.down = down
	h.mu.Unlock()
}

func (h *deleteDownHost) DeleteBranch(ctx context.Context, id, branch string) error {
	h.mu.Lock()
	down := h.down
	h.mu.Unlock()
	if down {
		return errors.New("code host unreachable")
	}
	return h.Fake.DeleteBranch(ctx, id, branch)
}

// A group ends while the code host can't be asked to delete its branch: the
// branch stays until the saved wait comes, then it is deleted, and only
// then is the wait over. The branch of a train that still runs is never
// touched.
func TestTrainEndedBranchDeletedOnceTheHostIsBack(t *testing.T) {
	t.Parallel()
	clock := &trainClock{now: time.Date(2027, 1, 2, 14, 30, 0, 0, time.UTC)}
	rows := newMemDueWork()
	app, ops, mem, f := trainSite(t)
	app.Now = clock.Now
	trainReadScheduler(t, app, clock, rows, "copy-1")
	host := &deleteDownHost{Fake: f}
	app.train().host = host
	if _, err := app.Due.RunDue(context.Background(), time.Minute); err != nil {
		t.Fatal(err)
	}
	ready(app, 1, 2)
	r := running(t, mem)
	ops.ciState = github.ChecksPassing
	host.set(true)
	trainsOff(t, app)
	trainCIEvent(t, app, r.Number)
	if _, _, ok := f.Branch("r1", r.Branch); !ok {
		t.Fatal("the branch was deleted while the code host was down")
	}
	next := trainReadNext(rows)
	if !next.After(clock.Now()) {
		t.Fatalf("no wait saved to delete the branch again (next %v)", next)
	}

	// A restart, or another copy taking the saved row: this copy's memory
	// is empty, only the test's stand-ins for the database and host stay.
	old := app.train()
	app.per.train.clear()
	fresh := app.train()
	fresh.ops, fresh.store, fresh.markStore, fresh.host, fresh.line, fresh.ciDelay = old.ops, old.store, old.markStore, old.host, old.line, old.ciDelay

	host.set(false)
	clock.add(trainReadRetry + time.Second)
	rep, err := app.Due.RunDue(context.Background(), time.Minute)
	if err != nil || len(rep.Ran) != 1 || rep.Ran[0].Err != nil {
		t.Fatalf("ran %+v, %v; want the train read once, without an error", rep.Ran, err)
	}
	if _, _, ok := f.Branch("r1", r.Branch); ok {
		t.Error("the ended train's branch is still there")
	}
}

// trainsOff turns merge.train off in acme/app's saved settings.
func trainsOff(t *testing.T, app *Server) {
	t.Helper()
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.Train = config.TrainOff }); err != nil {
		t.Fatal(err)
	}
}

package web

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/mergequeue"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/testdb"
)

// A second merge train on top of the first (#1170), against PostgreSQL:
// the trains are saved in the database, as on a real server.

// stackOps is trainOpsFake whose CI is green on the heads in green, and as
// trainOpsFake says elsewhere.
type stackOps struct {
	*trainOpsFake
	gmu   sync.Mutex
	green map[string]bool
}

func (o *stackOps) ci(ctx context.Context, repo, base, sha string) (string, string, error) {
	o.gmu.Lock()
	green := o.green[sha]
	o.gmu.Unlock()
	if green {
		return github.ChecksPassing, "", nil
	}
	return o.trainOpsFake.ci(ctx, repo, base, sha)
}

// passOn makes CI green on sha.
func (o *stackOps) passOn(sha string) {
	o.gmu.Lock()
	defer o.gmu.Unlock()
	o.green[sha] = true
}

// stackHost is the made-up host of a split (aliasHost) that also stops
// runs, recording each ask by branch. Its merges into a train branch answer
// full SHAs, as a real host's do, standing for the fake's commits (the
// ops' alias), so a train can be built on another train's head.
type stackHost struct {
	aliasHost
	mu      *sync.Mutex
	stopped *[]string
	merges  *int
}

func (h stackHost) MergeInto(ctx context.Context, id, branch, head string) (string, error) {
	sha, err := h.Fake.MergeInto(ctx, id, branch, head)
	if err != nil {
		return sha, err
	}
	h.mu.Lock()
	*h.merges++
	full := trainSHA("f" + itoa(*h.merges))
	h.mu.Unlock()
	h.ops.mu.Lock()
	h.ops.alias[full] = sha
	h.ops.mu.Unlock()
	return full, nil
}

// StartCI starts CI on the fake's commit head stands for.
func (h stackHost) StartCI(ctx context.Context, id, branch, head string) (string, error) {
	h.ops.mu.Lock()
	sha, ok := h.ops.alias[head]
	h.ops.mu.Unlock()
	if !ok {
		sha = head
	}
	if _, err := h.Fake.StartCI(ctx, id, branch, sha); err != nil {
		return "", err
	}
	return head, nil
}

// SameTree follows the aliases all the way to the fake's commits.
func (h stackHost) SameTree(ctx context.Context, id, a, b string) (bool, error) {
	h.ops.mu.Lock()
	for x, ok := h.ops.alias[a]; ok; x, ok = h.ops.alias[a] {
		a = x
	}
	for x, ok := h.ops.alias[b]; ok; x, ok = h.ops.alias[b] {
		b = x
	}
	h.ops.mu.Unlock()
	return h.Fake.SameTree(ctx, id, a, b)
}

func (h stackHost) CancelRuns(_ context.Context, _, branch, _ string) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	*h.stopped = append(*h.stopped, branch)
	return 1, nil
}

func (h stackHost) stops() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(*h.stopped)
}

// stackDB is a fresh database for trains.
func stackDB(t *testing.T) *store.DB {
	t.Helper()
	url := testdb.Fresh(t, store.SchemaKey(), func(ctx context.Context, url string) error {
		db, err := store.Open(ctx, url)
		if err == nil {
			db.Close()
		}
		return err
	})
	db, err := store.Open(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	return db
}

// stackSite is trainSplitSite with 6 open pull requests, its trains saved in
// db, on a host that stops runs; atOnce is merge.trains_at_once.
func stackSite(t *testing.T, db *store.DB, atOnce string) (*Server, *stackOps, stackHost) {
	t.Helper()
	app, ops, _ := trainSplitSite(t, 6)
	cfgFor := app.Router.ConfigFor
	app.Router.ConfigFor = func(repo string) (config.Config, error) {
		c := app.Router.Config
		if cfgFor != nil {
			var err error
			if c, err = cfgFor(repo); err != nil {
				return c, err
			}
		}
		c.Train.AtOnce = atOnce
		return c, nil
	}
	for pr := 1; pr <= 6; pr++ {
		app.keepAnswer(gatherAnswer(pr)) // so holds have words to show
	}
	so := &stackOps{trainOpsFake: ops, green: map[string]bool{}}
	h := stackHost{aliasHost: aliasHost{Fake: ops.f, ops: ops}, mu: &sync.Mutex{}, stopped: &[]string{}, merges: new(int)}
	st := app.train()
	st.ops, st.store, st.host = so, db, h
	return app, so, h
}

// copyOf is a second server copy on the same database, host and CI, with
// nothing in memory.
func copyOf(t *testing.T, db *store.DB, ops *stackOps, h stackHost) *Server {
	t.Helper()
	app, _ := checkSite(t, "", "")
	st := app.train()
	st.ops, st.store, st.host, st.ciDelay = ops, db, h, 0
	return app
}

// twoTrains builds train #1 of #1 and #2, then train #2 of #3 and #4 on
// top of it, as the checks of ready pull requests do.
func twoTrains(t *testing.T, app *Server, db *store.DB) (first, second store.MergeTrain) {
	t.Helper()
	ctx := context.Background()
	ready(app, 1, 2)
	ready(app, 3, 4)
	first, ok, err := db.MergeTrainRunning(ctx, "acme/app")
	if err != nil || !ok || first.Number != 1 {
		t.Fatalf("first train: %+v %v %v", first, ok, err)
	}
	on, err := db.MergeTrainsOn(ctx, "acme/app", first.Number)
	if err != nil || len(on) != 1 {
		t.Fatalf("trains on #1: %+v %v", on, err)
	}
	second = on[0]
	if second.On != 1 || second.Base != first.Head || second.State != store.MergeTrainTesting || len(second.Pulls) != 2 ||
		second.Pulls[0].PR != 3 || second.Pulls[1].PR != 4 {
		t.Fatalf("second train %+v, want #3 and #4 on #1's head %s", second, first.Head)
	}
	return first, second
}

// endedWhys is repo's trains that ended, as "#n why", oldest first.
func endedWhys(t *testing.T, db *store.DB) []string {
	t.Helper()
	ended, err := db.EndedMergeTrains(context.Background(), "acme/app", time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for i := len(ended) - 1; i >= 0; i-- {
		out = append(out, "#"+itoa(ended[i].Number)+" "+ended[i].Why)
	}
	return out
}

// The second train is tested on the first one's head, and lands right
// after the first merged in full: main then holds the second's files.
func TestSecondTrainLandsAfterFirst(t *testing.T) {
	t.Parallel()
	db := stackDB(t)
	app, ops, h := stackSite(t, db, "auto")
	first, second := twoTrains(t, app, db)
	ops.passOn(second.Head)
	ops.passOn(first.Head)
	trainCIEvent(t, app, 1)
	landed, base := ops.got()
	if !slices.Equal(landed, []int{1, 2, 3, 4}) {
		t.Fatalf("merged %v, want 1 to 4; ended %v", landed, endedWhys(t, db))
	}
	if same, err := h.SameTree(context.Background(), "r1", base, second.Head); !same || err != nil {
		t.Errorf("main (%s) doesn't hold the second train's files (%s): %v", base, second.Head, err)
	}
	if got := endedWhys(t, db); !slices.Equal(got, []string{"#1 landed", "#2 landed"}) {
		t.Errorf("ended %v", got)
	}
	if got := h.stops(); len(got) != 0 {
		t.Errorf("stopped CI on %v", got)
	}
}

// Green on the second train while the first still tests merges nothing:
// the second waits for the first.
func TestSecondGreenFirstWaits(t *testing.T) {
	t.Parallel()
	db := stackDB(t)
	app, ops, _ := stackSite(t, db, "auto")
	_, second := twoTrains(t, app, db)
	ops.passOn(second.Head)
	trainCIEvent(t, app, 2)
	trainCIEvent(t, app, 1)
	if landed, _ := ops.got(); len(landed) != 0 {
		t.Fatalf("merged %v while the first train tests", landed)
	}
	on, err := db.MergeTrainsOn(context.Background(), "acme/app", 1)
	if err != nil || len(on) != 1 || on[0].Number != 2 {
		t.Fatalf("the second train doesn't wait: %+v %v", on, err)
	}
	if why := gatherHeldWhy(app, 3); why != stackedTrainWhy(runningOf(second)) {
		t.Errorf("#3 says %q", why)
	}
}

// secondEnded checks that train #2 ended because the train under it ended,
// its CI was stopped, and its pull requests were checked again, each with
// its place in line kept (its first ready time).
func secondEnded(t *testing.T, app *Server, db *store.DB, h stackHost, firsts map[int]bool) {
	t.Helper()
	if got := endedWhys(t, db); !slices.Contains(got, "#2 "+store.MergeTrainUnder) {
		t.Errorf("ended %v, want #2 under", got)
	}
	if on, _ := db.MergeTrainsOn(context.Background(), "acme/app", 1); len(on) != 0 {
		t.Errorf("still on #1: %+v", on)
	}
	if got := h.stops(); !slices.Contains(got, mergequeue.TrainBranch(2)) {
		t.Errorf("stopped CI on %v, want %s", got, mergequeue.TrainBranch(2))
	}
	if _, _, ok := h.Branch("r1", mergequeue.TrainBranch(2)); ok {
		t.Error("the second train's branch is still there")
	}
	if q := queuedPRs(app); !q[3] || !q[4] {
		t.Errorf("checked again: %v, want #3 and #4", q)
	}
	for _, pr := range []int{3, 4} {
		m, ok, err := app.trainMarkOf(context.Background(), "acme/app", pr)
		if err != nil || !ok || m.First.IsZero() != !firsts[pr] {
			t.Errorf("#%d's place in line: %+v %v %v", pr, m, ok, err)
		}
	}
}

// A red first train ends the second, stops its tests, and its pull
// requests keep their place.
func TestSecondEndsWhenFirstIsRed(t *testing.T) {
	t.Parallel()
	db := stackDB(t)
	app, ops, h := stackSite(t, db, "auto")
	twoTrains(t, app, db)
	clear(app.queue().due)
	ops.mu.Lock()
	ops.ciState = github.ChecksFailing
	ops.mu.Unlock()
	trainCIEvent(t, app, 1)
	if landed, _ := ops.got(); len(landed) != 0 {
		t.Fatalf("merged %v", landed)
	}
	secondEnded(t, app, db, h, map[int]bool{3: true, 4: true})
}

// A first train that merges only part of its pull requests (main moved
// after #1) ends the second.
func TestSecondEndsWhenFirstLandsInPart(t *testing.T) {
	t.Parallel()
	db := stackDB(t)
	app, ops, h := stackSite(t, db, "auto")
	first, second := twoTrains(t, app, db)
	clear(app.queue().due)
	ops.mu.Lock()
	ops.moveAt = 1
	ops.mu.Unlock()
	ops.passOn(second.Head)
	ops.passOn(first.Head)
	trainCIEvent(t, app, 1)
	if landed, _ := ops.got(); !slices.Equal(landed, []int{1}) {
		t.Fatalf("merged %v, want only #1", landed)
	}
	secondEnded(t, app, db, h, map[int]bool{3: true, 4: true})
}

// A pull request leaving the first train (a new push) ends the second too.
func TestSecondEndsWhenFirstLosesAPull(t *testing.T) {
	t.Parallel()
	db := stackDB(t)
	app, _, h := stackSite(t, db, "auto")
	twoTrains(t, app, db)
	clear(app.queue().due)
	if !app.trainOut(context.Background(), "acme/app", 2, "it moved on to a new commit") {
		t.Fatal("#2 didn't leave the first train")
	}
	secondEnded(t, app, db, h, map[int]bool{3: true, 4: true})
}

// After a restart, with two server copies on one database, the trains land
// once: the copy that gets the first train's CI lands both, and the other
// copy's events merge nothing more.
func TestStackAfterRestart(t *testing.T) {
	t.Parallel()
	db := stackDB(t)
	a, ops, h := stackSite(t, db, "auto")
	first, second := twoTrains(t, a, db)
	b := copyOf(t, db, ops, h)
	ops.passOn(second.Head)
	ops.passOn(first.Head)
	trainCIEvent(t, b, 1)
	trainCIEvent(t, a, 1)
	trainCIEvent(t, a, 2)
	trainCIEvent(t, b, 2)
	if landed, _ := ops.got(); !slices.Equal(landed, []int{1, 2, 3, 4}) {
		t.Fatalf("merged %v, want 1 to 4 once each", landed)
	}
	if got := endedWhys(t, db); !slices.Equal(got, []string{"#1 landed", "#2 landed"}) {
		t.Errorf("ended %v", got)
	}
}

// With merge.trains_at_once set to 1, the ready pull requests wait for the
// next train: none starts on top.
func TestOneTrainWhenSetTo1(t *testing.T) {
	t.Parallel()
	db := stackDB(t)
	app, _, _ := stackSite(t, db, "1")
	ready(app, 1, 2)
	ready(app, 3, 4)
	r, ok, err := db.MergeTrainRunning(context.Background(), "acme/app")
	if err != nil || !ok || len(r.Pulls) != 2 {
		t.Fatalf("first train %+v %v %v", r, ok, err)
	}
	if on, err := db.MergeTrainsOn(context.Background(), "acme/app", r.Number); err != nil || len(on) != 0 {
		t.Fatalf("a train started on top: %+v %v", on, err)
	}
	if why := gatherHeldWhy(app, 4); why != waitsTrainWhy(runningOf(r)) {
		t.Errorf("#4 says %q", why)
	}
}

// The Rules page shows the trains at once, saves fewer at once, asks with
// its "Looser:" line before more, and refuses a value it doesn't offer.
func TestRulesTrainsAtOnce(t *testing.T) {
	t.Parallel()
	site, app := settingsSite(t)
	inForce := func() config.Config { return app.Settings.For("acme/app").Apply(app.Settings.Base) }
	c := noFollow()
	_, body := get(t, c, site.URL+"/r/acme/app/rules?open=more")
	if want := `<input type="radio" name="trains_at_once" value="auto" checked form="rules-form">`; !strings.Contains(body, want) {
		t.Fatalf("no %s", want)
	}
	// Fewer: saved at once.
	v := openRules(t, c, site.URL)
	v.Set("trains_at_once", "1")
	if resp, body := sendForm(t, c, site.URL, v); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("1: %d\n%s", resp.StatusCode, body)
	}
	if got := inForce().TrainsAtOnce(); got != 1 {
		t.Fatalf("after 1: %d at once", got)
	}
	// More is looser: its line first, nothing saved until Use it.
	v = openRules(t, c, site.URL)
	v.Set("trains_at_once", "3")
	resp, body := sendForm(t, c, site.URL, v)
	confirm, action, ok := confirmIn(body)
	if resp.StatusCode != http.StatusConflict || !ok || action != saveAllAction || !strings.HasPrefix(confirm, "Looser: up to 3 merge trains") {
		t.Fatalf("3: %d, %q\n%s", resp.StatusCode, confirm, body)
	}
	if got := inForce().TrainsAtOnce(); got != 1 {
		t.Fatalf("saved before Use it: %d", got)
	}
	// A value the page doesn't offer: refused, nothing saved.
	v = openRules(t, c, site.URL)
	v.Set("trains_at_once", "9")
	if resp, _ := sendForm(t, c, site.URL, v); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("9: %d", resp.StatusCode)
	}
	if got := inForce().TrainsAtOnce(); got != 1 {
		t.Errorf("after 9: %d at once", got)
	}
}

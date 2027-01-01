package web

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/mergequeue"
	"github.com/mergepace/mergepace/internal/store"
)

// sharedMarks is a train mark store two server copies share, as the
// database is shared.
func sharedMarks() TrainMarkStore {
	return memTrainMarks{&trainState{marks: listcache.NewLRU[string, trainMark](trainMarksMax, trainMarksPerRepo, trainMarkRepo)}}
}

// twoTrainCopies is two server copies of trainSite sharing what the database
// shares: the trains, the marks and the code host.
func twoTrainCopies(t *testing.T) (a, b *Server, ops *trainOpsFake, mem *memTrains) {
	t.Helper()
	a, ops, mem, f := trainSite(t)
	b, _ = checkSite(t, "", "")
	marks := sharedMarks()
	a.train().markStore = marks
	st := b.train()
	st.ops, st.store, st.host, st.ciDelay, st.markStore = ops, mem, f, 0, marks
	return a, b, ops, mem
}

// Two approved pull requests held by the fresh-base rule, checked on two
// different server copies, form one train (#6452): the marks are saved, not
// kept in one copy's memory.
func TestTrainFormsAcrossCopies(t *testing.T) {
	t.Parallel()
	a, b, _, mem := twoTrainCopies(t)
	ctx := context.Background()
	held := "Waiting: main moved under this pull request"
	ans := func(pr int) mergeAnswer {
		return mergeAnswer{Repo: "acme/app", PR: pr, Head: trainSHA(itoa(pr)), wasAllowed: true, brake: held, base: "main"}
	}

	// Held on copy a, decided on copy b: still a candidate.
	a.trainNoteHeld("acme/app", 1, trainSHA("1"), held)
	if !b.trainCandidate(ctx, ans(1)) {
		t.Fatal("#1, held on another copy, isn't a candidate here")
	}
	a.trainJoin(ctx, ans(1))
	if _, ok, _ := mem.MergeTrainRunning(ctx, "acme/app"); ok {
		t.Fatal("a train of one was built")
	}
	b.trainNoteHeld("acme/app", 2, trainSHA("2"), held)
	if !a.trainCandidate(ctx, ans(2)) {
		t.Fatal("#2, held on another copy, isn't a candidate here")
	}
	b.trainJoin(ctx, ans(2))
	r := running(t, mem)
	var prs []int
	for _, p := range r.Pulls {
		prs = append(prs, p.PR)
	}
	if !slices.Equal(prs, []int{1, 2}) {
		t.Fatalf("train of %v, want #1 and #2", prs)
	}

	// A restart (a copy with nothing in memory) sees them as before.
	c, _ := checkSite(t, "", "")
	c.train().markStore = a.train().markStore
	c.train().ops = a.train().ops
	if got := c.trainReady("acme/app", c.Now()); len(got) != 2 {
		t.Fatalf("ready after a restart: %v, want #1 and #2", got)
	}
}

// With branch updates on and two approved pull requests behind main in one
// folder, neither is brought up to date on its own while their train forms
// (#6452): they are tested together. One ready alone is brought up to date
// as before, and so is one that isn't ready for a train.
func TestTrainFormingGetsNoLoneUpdate(t *testing.T) {
	t.Parallel()
	app, _, mem, _ := trainSite(t)
	now := app.Now()
	wants := []catchUpPull{
		{pr: 1, head: trainSHA("1"), since: now.Add(-2 * time.Hour)},
		{pr: 2, head: trainSHA("2"), since: now.Add(-time.Hour)},
		{pr: 9, head: trainSHA("9"), since: now},
	}

	// #1 alone is ready: no train of one, so it takes the slot as before.
	ready(app, 1)
	if ok, why := app.mayCatchUp("acme/app", 1, wants); !ok {
		t.Fatalf("#1, the only one ready, isn't brought up to date: %q", why)
	}

	// Another copy is building meanwhile, so no train runs yet: the two
	// ready wait for it, and #9 (not ready) takes the slot.
	if !app.trainBusy("acme/app") {
		t.Fatal("busy")
	}
	ready(app, 2)
	if _, ok, _ := mem.MergeTrainRunning(context.Background(), "acme/app"); ok {
		t.Fatal("a train was built while busy")
	}
	for _, pr := range []int{1, 2} {
		if ok, why := app.mayCatchUp("acme/app", pr, wants); ok || why != trainFormingWhy {
			t.Errorf("#%d is brought up to date on its own while its train forms: %v %q", pr, ok, why)
		}
	}
	if ok, why := app.mayCatchUp("acme/app", 9, wants); !ok {
		t.Errorf("#9, not ready for a train, isn't brought up to date: %q", why)
	}

	// The next check builds the train: still no update for either.
	app.trainDone("acme/app")
	ready(app, 2)
	running(t, mem)
	for _, pr := range []int{1, 2} {
		if ok, why := app.mayCatchUp("acme/app", pr, wants); ok || why != "Being tested together with others (group #1)" {
			t.Errorf("#%d in the train: %v %q", pr, ok, why)
		}
	}
}

// Marks that can't be read or saved fail closed: no pull request joins a
// train, none is built, and branch updates go on as without trains.
func TestTrainMarksUnreadable(t *testing.T) {
	t.Parallel()
	app, _, mem, _ := trainSite(t)
	app.train().markStore = brokenMarks{}
	ctx := context.Background()
	ans := mergeAnswer{Repo: "acme/app", PR: 1, Head: trainSHA("1"), wasAllowed: true, brake: "Waiting: main moved", base: "main"}
	app.trainNoteHeld("acme/app", 1, ans.Head, ans.brake)
	if app.trainCandidate(ctx, ans) {
		t.Error("a candidate while marks can't be read")
	}
	ready(app, 1, 2)
	if _, ok, _ := mem.MergeTrainRunning(ctx, "acme/app"); ok {
		t.Error("a train was built while marks can't be read")
	}
	if got := app.trainForming("acme/app"); got != nil {
		t.Errorf("forming %v while marks can't be read", got)
	}
}

// A push moves a ready pull request on: its mark on the old head isn't
// ready any more, on any copy (#6452).
func TestTrainPushUnreadies(t *testing.T) {
	t.Parallel()
	a, b, _, _ := twoTrainCopies(t)
	ready(a, 1)
	var p webhookPayload
	body := `{"action":"synchronize","repository":{"full_name":"acme/app"},"pull_request":{"number":1,"head":{"sha":"` + trainSHA("111") + `"}}}`
	if err := json.Unmarshal([]byte(body), &p); err != nil {
		t.Fatal(err)
	}
	b.noteTrainEvent(context.Background(), "pull_request", &p)
	if got := a.trainReady("acme/app", a.Now()); len(got) != 0 {
		t.Fatalf("still ready on its old head after a push: %v", got)
	}
}

// brokenMarks is a train mark store that can't be read or saved.
type brokenMarks struct{}

var errMarks = errors.New("marks unavailable")

func (brokenMarks) EditTrainMark(context.Context, string, int, time.Time, func(store.TrainMark, bool) (store.TrainMark, store.TrainMarkEdit)) (store.TrainMark, bool, error) {
	return store.TrainMark{}, false, errMarks
}

func (brokenMarks) TrainMarkOf(context.Context, string, int) (store.TrainMark, bool, error) {
	return store.TrainMark{}, false, errMarks
}

func (brokenMarks) ReadyTrainMarks(context.Context, string, time.Time) ([]store.TrainMark, error) {
	return nil, errMarks
}

func (brokenMarks) DropTrainMarks(context.Context, string, []int) error { return errMarks }

// While the first train after a stop is being gathered, the one pull
// request ready so far isn't brought up to date on its own (#1043): more
// may join it, and its tests would run twice. When the gather ends with it
// alone, it is brought up to date at once, whether the last planned check
// ended it or its limit passed.
func TestTrainGatherGetsNoLoneUpdate(t *testing.T) {
	t.Parallel()
	for _, end := range []string{"last check", "limit"} {
		t.Run(end, func(t *testing.T) {
			t.Parallel()
			app, mem, clock := gatherSite(t, 2)
			wants := []catchUpPull{{pr: 1, head: trainSHA("1"), since: clock.Now().Add(-time.Hour)}}
			gatherCheck(t, app, 1, true)
			if ok, why := app.mayCatchUp("acme/app", 1, wants); ok || why != trainFormingWhy {
				t.Fatalf("#1 is brought up to date on its own while the gather waits: %v %q", ok, why)
			}
			if end == "limit" {
				clock.move(mergequeue.GatherLimit + 2*time.Second)
			} else {
				gatherCheck(t, app, 2, false)
			}
			if _, ok, _ := mem.MergeTrainRunning(context.Background(), "acme/app"); ok {
				t.Fatal("a train of one was built")
			}
			if ok, why := app.mayCatchUp("acme/app", 1, wants); !ok {
				t.Errorf("#1, left alone when the gather ended, isn't brought up to date: %q", why)
			}
		})
	}
}

package stats

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mergepace/mergepace/internal/events"
)

func TestOffsetsSpreadRepositories(t *testing.T) {
	seen := map[time.Duration]bool{}
	for i := 0; i < 40; i++ {
		o := Offset(fmt.Sprintf("acme/repo-%d", i), ActiveEvery)
		if o < 0 || o >= ActiveEvery {
			t.Fatalf("offset %v outside the period", o)
		}
		seen[o] = true
	}
	if len(seen) < 30 {
		t.Errorf("40 repositories share only %d offsets", len(seen))
	}
	if Offset("Acme/App", ActiveEvery) != Offset(" acme/app ", ActiveEvery) {
		t.Error("the offset depends on letter case or spaces")
	}
}

func TestActiveRepositoriesRefreshEveryFifteenMinutes(t *testing.T) {
	f := &fakeStore{active: []string{"acme/a", "acme/b", "acme/c"}, known: []string{"acme/a", "acme/b", "acme/c"}}
	w, clock := newWorker(f)
	step(w) // just started: the slot it finds counts as done
	if got := f.savedRepos(); len(got) != 0 {
		t.Fatalf("a fresh worker refreshed %v at once", got)
	}
	first := map[string]time.Time{}
	counts := map[string]int{}
	for m := 1; m <= 60; m++ {
		*clock = wnow.Add(time.Duration(m) * time.Minute)
		f.reset()
		step(w)
		for _, r := range f.savedRepos() {
			counts[r]++
			if _, ok := first[r]; !ok {
				first[r] = *clock
			}
		}
	}
	for _, r := range f.active {
		if counts[r] < 3 || counts[r] > 4 {
			t.Errorf("%s refreshed %d times in an hour, want 3 or 4", r, counts[r])
		}
	}
	// Different offsets: not all in the same minute.
	if first["acme/a"].Equal(first["acme/b"]) && first["acme/b"].Equal(first["acme/c"]) {
		t.Error("all three repositories refreshed in the same minute")
	}
}

func TestKickIsMergedWithinFiveMinutes(t *testing.T) {
	f := &fakeStore{active: []string{"acme/a"}, known: []string{"acme/a"}}
	w, clock := newWorker(f)
	step(w)
	w.Kick("acme/a")
	step(w)
	if got := f.savedRepos(); !reflect.DeepEqual(got, []string{"acme/a"}) {
		t.Fatalf("after a kick: %v", got)
	}
	// More kicks within five minutes make one refresh, when the gap is over.
	for i := 0; i < 3; i++ {
		*clock = clock.Add(time.Minute)
		w.Kick("Acme/A")
		step(w)
	}
	if got := f.savedRepos(); len(got) != 1 {
		t.Fatalf("kicks within the gap refreshed again: %v", got)
	}
	*clock = wnow.Add(KickGap)
	step(w)
	if got := f.savedRepos(); len(got) != 2 {
		t.Fatalf("the kept kick didn't run once the gap was over: %v", got)
	}
	*clock = clock.Add(time.Minute)
	step(w)
	if got := f.savedRepos(); len(got) != 2 {
		t.Fatalf("one kick refreshed twice: %v", got)
	}
}

func TestNeverMoreThanFourAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var repos []string
		for i := 0; i < 10; i++ {
			repos = append(repos, fmt.Sprintf("acme/r%d", i))
		}
		f := &fakeStore{known: repos, gate: make(chan struct{})}
		w, _ := newWorker(f) // quiet repositories are refreshed when first seen
		done := make(chan struct{})
		go func() { w.Step(context.Background()); close(done) }()
		<-done
		synctest.Wait() // every refresh that can start is inside its read
		f.mu.Lock()
		if cur := f.cur; cur != MaxAtOnce {
			t.Fatalf("%d refreshes running, want %d", cur, MaxAtOnce)
		}
		f.mu.Unlock()
		w.Step(context.Background()) // asking again starts none while 4 run
		synctest.Wait()
		f.mu.Lock()
		if f.cur != MaxAtOnce {
			t.Errorf("%d running after another step", f.cur)
		}
		f.mu.Unlock()
		close(f.gate)
		w.Wait()
		for i := 0; i < 5; i++ { // the rest follow on later ticks
			step(w)
		}
		if got := len(f.savedRepos()); got != 10 {
			t.Errorf("%d repositories refreshed, want 10", got)
		}
		if f.most > MaxAtOnce {
			t.Errorf("%d at once, most allowed %d", f.most, MaxAtOnce)
		}
	})
}

func TestHeldLockSkips(t *testing.T) {
	f := &fakeStore{known: []string{"acme/a", "acme/b"}, locked: map[string]bool{"acme/a": true}}
	w, _ := newWorker(f)
	step(w)
	if got := f.savedRepos(); !reflect.DeepEqual(got, []string{"acme/b"}) {
		t.Fatalf("refreshed %v, want only acme/b", got)
	}
}

func TestQuietRepositoryOnceADay(t *testing.T) {
	f := &fakeStore{known: []string{"acme/quiet"}}
	w, clock := newWorker(f)
	reads := 0
	w.OpenPulls = func(string) ([]OpenPull, bool) { reads++; return nil, false }
	count := 0
	for m := 0; m < 3*24*60; m += 7 {
		*clock = wnow.Add(time.Duration(m) * time.Minute)
		before := len(f.savedRepos())
		step(w)
		count += len(f.savedRepos()) - before
	}
	if count < 3 || count > 4 {
		t.Errorf("a quiet repository was refreshed %d times in 3 days, want 3 (4 with the first sight)", count)
	}
	if f.deletes < 2 || f.deletes > 4 {
		t.Errorf("old rows deleted %d times in 3 days, want about once a day", f.deletes)
	}
}

func TestSecondRunWritesTheSameRows(t *testing.T) {
	ev := func(m int, kind string, pr int, task, detail string) Event {
		return Event{ID: int64(m + 1), Event: events.Event{At: wnow.Add(time.Duration(m-300) * time.Minute), Repo: "acme/app", Kind: kind, PR: pr, Task: task, Detail: detail}}
	}
	f := &fakeStore{evs: map[string][]Event{"acme/app": {
		ev(1, TaskSeen, 0, "#7", ""),
		ev(2, events.ClaimGranted, 0, "#7", ""),
		ev(10, events.PROpened, 3, "#7", "agent"),
		ev(11, events.PRPhase, 3, "", "tests abc 1 tests"),
		ev(20, events.PRPhase, 3, "", "ready abc 2 default"),
		ev(30, events.PRMerged, 3, "#7", ""),
	}}}
	w, _ := newWorker(f)
	w.OpenPulls = func(string) ([]OpenPull, bool) {
		return []OpenPull{{Number: 3, Agent: true, Files: []string{"a.go"}}}, true
	}
	for i := 0; i < 2; i++ {
		if err := w.Refresh(context.Background(), "acme/app", wnow); err != nil {
			t.Fatal(err)
		}
	}
	if len(f.saved) != 2 {
		t.Fatalf("%d saves", len(f.saved))
	}
	if len(f.saved[0].Pulls) != 1 || len(f.saved[0].Tasks) != 1 || len(f.saved[0].Days) == 0 {
		t.Fatalf("rows = %+v", f.saved[0])
	}
	if !reflect.DeepEqual(f.saved[0], f.saved[1]) {
		t.Errorf("the second run wrote other rows:\n%+v\n%+v", f.saved[0], f.saved[1])
	}
	from := time.Date(2026, 11, 5, 0, 0, 0, 0, time.UTC)
	for _, d := range f.saved[0].Days {
		if d.Date.Before(from) {
			t.Errorf("a row for %v is older than yesterday", d.Date)
		}
	}
}

func TestOldPullRequestEventsAreReadForOpenOnes(t *testing.T) {
	old := Event{ID: 1, Event: events.Event{At: wnow.Add(-10 * 24 * time.Hour), Repo: "acme/app", Kind: events.PROpened, PR: 9, Detail: "agent"}}
	f := &fakeStore{evs: map[string][]Event{"acme/app": {old}}}
	w, _ := newWorker(f)
	w.OpenPulls = func(string) ([]OpenPull, bool) { return []OpenPull{{Number: 9, Agent: true}}, true }
	if err := w.Refresh(context.Background(), "acme/app", wnow); err != nil {
		t.Fatal(err)
	}
	if len(f.saved) != 1 || len(f.saved[0].Pulls) != 1 || f.saved[0].Pulls[0].PR != 9 {
		t.Fatalf("saved = %+v", f.saved)
	}
}

func TestRepositoryWithOpenAgentPullsIsActive(t *testing.T) {
	f := &fakeStore{known: []string{"acme/app"}}
	w, clock := newWorker(f)
	w.OpenRepos = func() []string { return []string{"acme/app"} }
	w.OpenPulls = func(string) ([]OpenPull, bool) { return []OpenPull{{Number: 1, Agent: true}}, true }
	step(w)
	f.reset()
	n := 0
	for m := 1; m <= 30; m++ {
		*clock = wnow.Add(time.Duration(m) * time.Minute)
		step(w)
	}
	n = len(f.savedRepos())
	if n != 2 {
		t.Errorf("refreshed %d times in 30 minutes, want 2 (every 15)", n)
	}
}

func TestSaveFailureIsRetriedAndLogged(t *testing.T) {
	f := &fakeStore{known: []string{"acme/a"}, failSave: errors.New("down")}
	w, _ := newWorker(f)
	var logged int
	w.Log = func(string, ...any) { logged++ }
	step(w)
	if logged != 1 {
		t.Errorf("logged %d times, want 1", logged)
	}
}

func TestHookRunsEveryFiveMinutes(t *testing.T) {
	f := &fakeStore{}
	w, clock := newWorker(f)
	var mu sync.Mutex
	runs := 0
	w.Hook = func() { mu.Lock(); runs++; mu.Unlock() }
	for m := 0; m < 20; m++ {
		*clock = wnow.Add(time.Duration(m) * time.Minute)
		step(w)
	}
	mu.Lock()
	defer mu.Unlock()
	if runs != 4 {
		t.Errorf("hook ran %d times in 20 minutes, want 4", runs)
	}
}

func TestWithoutStoreNothingRuns(t *testing.T) {
	w := &Worker{}
	w.Step(context.Background()) // doesn't panic
	w.Kick("acme/a")
}

func TestTaskSeenOncePerTaskAndAfterRestart(t *testing.T) {
	f := &fakeStore{}
	w, clock := newWorker(f)
	var got []events.Event
	w.Record = func(e events.Event) { got = append(got, e) }
	w.ReadyRepos = func() []string { return []string{"acme/app"} }
	read := wnow
	w.Ready = func(string) ([]string, time.Time, bool) { return []string{"#1", "#2"}, read, true }
	step(w)
	*clock = wnow.Add(time.Minute)
	read = wnow.Add(time.Minute)
	step(w) // the same tasks, a newer read
	if len(got) != 2 || got[0].Kind != events.TaskSeen || got[0].Task != "#1" || !got[0].At.Equal(wnow) {
		t.Fatalf("events = %+v, want one task_seen each for #1 and #2 at the first read", got)
	}
	w.Ready = func(string) ([]string, time.Time, bool) { return []string{"#1", "#2", "#3"}, read, true }
	read = wnow.Add(2 * time.Minute)
	step(w)
	if len(got) != 3 || got[2].Task != "#3" {
		t.Fatalf("events = %+v, want #3 added", got)
	}
	// A restart: a new worker starts empty, so each task is seen once more.
	w2, _ := newWorker(f)
	w2.Record, w2.ReadyRepos, w2.Ready = w.Record, w.ReadyRepos, w.Ready
	step(w2)
	if len(got) != 6 {
		t.Errorf("%d events after a restart, want 6 (one more each)", len(got))
	}
}

// task_seen says whether the task passed the check when first listed, in
// plain words only; a task the check doesn't list is "unknown". After a
// restart a second event follows, and the first stays the task's result.
func TestTaskSeenSavesTheCheck(t *testing.T) {
	f := &fakeStore{}
	w, _ := newWorker(f)
	var got []events.Event
	w.Record = func(e events.Event) { got = append(got, e) }
	w.ReadyRepos = func() []string { return []string{"acme/app"} }
	w.Ready = func(string) ([]string, time.Time, bool) { return []string{"#1", "#2", "#3", "#4"}, wnow, true }
	w.Checks = func(string) (map[string]string, bool) {
		return map[string]string{"#1": "passed", "#2": "failed", "#3": "free text from a task"}, true
	}
	step(w)
	want := []string{"passed", "failed", "unknown", "unknown"}
	if len(got) != 4 {
		t.Fatalf("events = %+v", got)
	}
	for i, e := range got {
		if e.Detail != want[i] {
			t.Errorf("%s detail = %q, want %q", e.Task, e.Detail, want[i])
		}
	}
	// A restart: the task is listed again and now passes; the first stays.
	w2, _ := newWorker(f)
	w2.Record = func(e events.Event) { got = append(got, e) }
	w2.ReadyRepos, w2.Ready = w.ReadyRepos, w.Ready
	w2.Checks = func(string) (map[string]string, bool) { return map[string]string{"#2": "passed"}, true }
	step(w2)
	if len(got) != 8 {
		t.Fatalf("events = %d, want a second task_seen each after the restart", len(got))
	}
	if r := FirstSeenCheck(got, "#2"); r != "failed" {
		t.Fatalf("result = %q, want the first event's \"failed\"", r)
	}
	if r := FirstSeenCheck(got, "#9"); r != "" {
		t.Fatalf("result = %q for a task never seen", r)
	}
}

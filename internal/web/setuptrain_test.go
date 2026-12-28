package web

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/mergequeue"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/setupcheck"
)

var trainRepoSeq atomic.Int64

// trainRepo makes a repository name no other test or run (-count) has used:
// the up-to-date answers are kept per repository in a package-level cache for
// 10 minutes, so a name used twice would find the first run's answer (#6504).
func trainRepo(name string) string {
	return "train-test/" + name + "-" + strconv.FormatInt(trainRepoSeq.Add(1), 10)
}

// trainServer is a server whose repositories have merge.train as given
// ("" is the default, auto) and merge.queue as given.
func trainServer(train, queue string) *Server {
	s := queueServer(queue)
	s.Router = &route.Router{ConfigFor: func(string) (config.Config, error) {
		var c config.Config
		c.Train = config.Train{Mode: train, Size: config.DefaultTrainSize}
		c.Merge.Queue = queue
		return c, nil
	}}
	return s
}

// saveUpToDate puts an answer for repo in the cache, as a finished
// background read would.
func saveUpToDate(t *testing.T, repo string, required, known bool) {
	t.Helper()
	done := make(chan struct{})
	var once sync.Once
	trainUpToDate.Ensure(repo, func(context.Context, string) (bool, bool, error) {
		defer once.Do(func() { close(done) })
		return required, known, nil
	})
	<-done
	want := setupcheck.NotRead
	switch {
	case known && required:
		want = setupcheck.Yes
	case known:
		want = setupcheck.No
	}
	waitUntil(t, "the answer to be saved", func() bool { return trainUpToDate.Known(repo) == want })
	if got := trainUpToDate.Known(repo); got != want {
		t.Fatalf("the saved answer for %s is %v, want %v", repo, got, want)
	}
}

// Both conditions keep the train off, each with its own Setup line; with
// both met the row is done and the train may be built.
func TestTrainRowConditions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, c := range []struct {
		name       string
		repo       string
		ci         setupcheck.Check
		upRequired bool
		upKnown    bool
		state      setupcheck.State
		problem    string
		allowed    bool
		detailHas  string
	}{
		{"both met", "train-test/ok", setupcheck.Yes, false, true, setupcheck.Done, "", true, "mergepace/train/**"},
		{"CI doesn't run on train branches", "train-test/noci", setupcheck.No, false, true, setupcheck.Optional, setupcheck.ProblemTrainCI, false, "on: push: branches: ['mergepace/train/**']"},
		{"CI not readable", "train-test/unreadci", setupcheck.NotRead, false, true, setupcheck.Unknown, "", false, ""},
		{"up to date required", "train-test/strict", setupcheck.Yes, true, true, setupcheck.Optional, setupcheck.ProblemTrainUpToDate, false, "Require branches to be up to date"},
		{"rule not readable", "train-test/unreadrule", setupcheck.Yes, false, false, setupcheck.Unknown, "", false, ""},
	} {
		c.repo = trainRepo(c.repo)
		saveUpToDate(t, c.repo, c.upRequired, c.upKnown)
		s := trainServer("", "")
		s.Setup = &queueCISetup{ci: c.ci}
		row, ok := s.trainRow(ctx, c.repo)
		if !ok || row.Key != setupcheck.KeyTrain || row.State != c.state || row.Problem != c.problem {
			t.Errorf("%s: %+v, %v; want state %v problem %q", c.name, row, ok, c.state, c.problem)
			continue
		}
		if !strings.Contains(row.Detail, c.detailHas) {
			t.Errorf("%s: detail %q lacks %q", c.name, row.Detail, c.detailHas)
		}
		if got := s.TrainAllowed(ctx, c.repo); got != c.allowed {
			t.Errorf("%s: TrainAllowed %v, want %v", c.name, got, c.allowed)
		}
	}
}

// Nothing saved about either fact (no Setup answer, no read yet) keeps the
// train off, and the row says it couldn't check.
func TestTrainOffWhenNothingRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := trainServer("", "")
	if _, ok := s.trainRow(ctx, "train-test/never"); ok {
		t.Error("a row shown with no Setup check that can read workflow files")
	}
	s.Setup = &queueCISetup{ci: setupcheck.NotRead}
	row, ok := s.trainRow(ctx, "train-test/never")
	if !ok || row.State != setupcheck.Unknown {
		t.Fatalf("got %+v, %v", row, ok)
	}
	if s.TrainAllowed(ctx, "train-test/never") {
		t.Error("a train is allowed with nothing read")
	}
}

// With merge.train off, or the host's queue on, there is no row and no
// train; a queue the server doesn't have counts as off.
func TestTrainRowOnlyWhereATrainCouldRun(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo := trainRepo("shows")
	saveUpToDate(t, repo, false, true)
	for _, c := range []struct {
		name, train, queue string
		shows              bool
	}{
		{"auto, no queue", "", "", true},
		{"auto, queue off", config.TrainAuto, "off", true},
		{"auto, unknown queue", "", "nope_queue", true},
		{"train off", config.TrainOff, "", false},
		{"queue on", "", "web_test_queue", false},
	} {
		s := trainServer(c.train, c.queue)
		s.Setup = &queueCISetup{ci: setupcheck.Yes}
		if _, ok := s.trainRow(ctx, repo); ok != c.shows {
			t.Errorf("%s: row shown %v, want %v", c.name, ok, c.shows)
		}
		if got := s.TrainAllowed(ctx, repo); got != c.shows {
			t.Errorf("%s: TrainAllowed %v, want %v", c.name, got, c.shows)
		}
		if _, on := s.trainEvent(repo); on != c.shows {
			t.Errorf("%s: train event read %v, want %v", c.name, on, c.shows)
		}
	}
	if _, ok := (&Server{}).trainRow(ctx, repo); ok {
		t.Error("unreadable settings showed a row")
	}
}

// The CI fact is asked with the train's event, and the up-to-date rule is
// read through the code host's reader only when the kept answer is old.
func TestTrainAsksForTheTrainEvent(t *testing.T) {
	t.Parallel()
	src := &queueCISetup{ci: setupcheck.Yes}
	s := trainServer("", "")
	s.Setup = src
	s.trainFacts(context.Background(), "train-test/event")
	if len(src.asked) != 1 || src.asked[0] != "train-test/event "+mergequeue.TrainCIEvent {
		t.Errorf("asked %v", src.asked)
	}
	if _, _, err := (&Server{}).readUpToDate(context.Background(), "a/b"); err == nil {
		t.Error("a server with no code host read the rule")
	}
}

// A merge decision reads the up-to-date rule itself when nothing is kept
// (after a restart), so the train doesn't wait for someone to open Setup:
// the first call says no, and once the read lands the train may run.
// It runs in a synctest bubble: synctest.Wait returns once the background
// read has kept its answer, with no polling and no wall-clock wait (#6553).
// Not parallel: it swaps trainReadUpToDate.
func TestTrainAllowedReadsTheRuleItself(t *testing.T) {
	old := trainReadUpToDate
	t.Cleanup(func() { trainReadUpToDate = old })
	synctest.Test(t, func(t *testing.T) {
		read := make(chan string, 4)
		// The fake read holds until the test lets it go, so the answer can't be
		// kept before the first TrainAllowed call has looked (#6504).
		release := make(chan struct{})
		trainReadUpToDate = func(_ *Server, _ context.Context, repo string) (bool, bool, error) {
			read <- repo
			<-release
			return false, true, nil
		}
		ctx := context.Background()
		repo := trainRepo("after-restart")
		s := trainServer("", "")
		s.Setup = &queueCISetup{ci: setupcheck.Yes}
		if s.TrainAllowed(ctx, repo) {
			t.Fatal("a train allowed before the rule was read")
		}
		if got := <-read; got != repo {
			t.Fatalf("read %q, want %q", got, repo)
		}
		close(release)
		synctest.Wait() // the read has returned and its answer is kept
		if !s.TrainAllowed(ctx, repo) {
			t.Error("no train once the rule was read")
		}
		synctest.Wait()
		select {
		case r := <-read:
			t.Errorf("read again within 10 minutes: %s", r)
		default:
		}
	})
}

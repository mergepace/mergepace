package sim

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/mergequeue"
)

// stackRun is how a day of merge trains went in runStack: each merged pull
// request's time from ready to merged, the test runs started, and the
// trains on top that ended with the one under them while holding only good
// pull requests (green trains that merged nothing).
type stackRun struct {
	waits      []time.Duration
	runs       int
	wasted     int
	merged     int
	leftUnseen int
}

// stackTrain is a train in runStack: its pull requests, the minute its CI
// finishes, and whether one of them breaks it.
type stackTrain struct {
	pulls []mergequeue.Ready
	done  time.Time
	red   bool
}

// stackParams are runStack's inputs.
type stackParams struct {
	most     int           // merge.trains_at_once
	every    time.Duration // a pull request gets ready this often
	hours    int           // pull requests arrive for this many hours
	ciTime   time.Duration // one train's CI run
	size     int           // merge.train_size
	breakOne int           // > 0: one pull request in breakOne breaks CI
}

// runStack plays a day of merge trains minute by minute on a fake clock, as
// the server decides them (internal/web/mergetrain.go, "A second train on
// top of the first"): pull requests get ready every p.every; with no train
// running, the oldest ready ones (mergequeue.OldestReady, up to p.size)
// make a train on the base branch; while trains run, one more is built on
// the top one when mergequeue.MayStack allows it, from the pull requests
// outside every train (mergequeue.OutsideTrains), with the code host's
// queue of test jobs read as empty (test machines free). Only the train on
// the base branch lands; a train on top that finished green lands as soon
// as the one under it landed in full. A red train ends every train on top
// (their pull requests keep their place in line); the pull request that
// broke it is found with one more run and leaves the line, the others go
// back to it once that run is done. This stands in for the split (trainsplit.go), whose own runs
// TestTrainSplitOnTheFakeHost measures.
func runStack(t *testing.T, p stackParams) stackRun {
	t.Helper()
	start := time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)
	end := start.Add(time.Duration(p.hours) * time.Hour)
	var (
		out     stackRun
		ready   []mergequeue.Ready
		trains  []*stackTrain // trains[0] is on the base branch
		next    = 1
		arrival = start
		// finding the pull request that broke a red train takes one more
		// run; no train starts on the base branch meanwhile
		finding time.Time
	)
	breaks := func(n int) bool { return p.breakOne > 0 && n%p.breakOne == p.breakOne/2 }
	build := func(now time.Time, from []mergequeue.Ready) {
		pulls := mergequeue.OldestReady(from)
		pulls = pulls[:min(len(pulls), p.size)]
		tr := &stackTrain{pulls: pulls, done: now.Add(p.ciTime)}
		tr.red = slices.ContainsFunc(pulls, func(r mergequeue.Ready) bool { return breaks(r.Number) })
		trains = append(trains, tr)
		out.runs++
	}
	running := func() []mergequeue.Running {
		var rs []mergequeue.Running
		for _, tr := range trains {
			var r mergequeue.Running
			for _, pr := range tr.pulls {
				r.Pulls = append(r.Pulls, mergequeue.TrainPull{Number: pr.Number})
			}
			rs = append(rs, r)
		}
		return rs
	}
	inTrain := func(n int) bool {
		return slices.ContainsFunc(running(), func(r mergequeue.Running) bool {
			return slices.ContainsFunc(r.Pulls, func(tp mergequeue.TrainPull) bool { return tp.Number == n })
		})
	}
	for now := start; now.Before(end.Add(24 * time.Hour)); now = now.Add(time.Minute) {
		for now.Before(end) && !arrival.After(now) {
			ready = append(ready, mergequeue.Ready{Number: next, Head: fmt.Sprintf("h%d", next), Since: arrival})
			next++
			arrival = arrival.Add(p.every)
		}
		// The train on the base branch is read once its CI is done; a train
		// on top is read once the one under it landed in full.
		for len(trains) > 0 && !trains[0].done.After(now) {
			bottom := trains[0]
			if !bottom.red {
				for _, pr := range bottom.pulls {
					out.waits = append(out.waits, now.Sub(pr.Since))
					ready = slices.DeleteFunc(ready, func(r mergequeue.Ready) bool { return r.Number == pr.Number })
				}
				out.merged += len(bottom.pulls)
				trains = trains[1:]
				continue
			}
			for _, above := range trains[1:] {
				if !above.red {
					out.wasted++
				}
			}
			out.runs++ // the run that finds the pull request that broke it
			ready = slices.DeleteFunc(ready, func(r mergequeue.Ready) bool {
				return breaks(r.Number) && slices.ContainsFunc(bottom.pulls, func(b mergequeue.Ready) bool { return b.Number == r.Number })
			})
			trains = nil
			finding = now.Add(p.ciTime)
		}
		if len(trains) == 0 {
			if len(ready) > 0 && !finding.After(now) {
				build(now, ready)
			}
			continue
		}
		outside := mergequeue.OutsideTrains(ready, running()...)
		if mergequeue.MayStack(mergequeue.StackFacts{Trains: len(trains), Most: p.most, Ready: len(outside), QueueKnown: true}) {
			build(now, outside)
		}
	}
	for _, r := range ready {
		if !inTrain(r.Number) && !breaks(r.Number) {
			out.leftUnseen++
		}
	}
	return out
}

// quantile is the q-th quantile of ds (nearest rank), 0 for none.
func quantile(ds []time.Duration, q float64) time.Duration {
	if len(ds) == 0 {
		return 0
	}
	s := slices.Clone(ds)
	slices.Sort(s)
	i := int(q*float64(len(s))+0.5) - 1
	return s[max(0, min(i, len(s)-1))]
}

// TestTrainStackTimes is the measurement #1170 asks for: 1 and 2 merge
// trains at once at 12 pull requests an hour, for 8 hours, with a 30-minute
// CI run and trains of up to 6, without failures and with one pull request
// in 12 breaking CI. It logs the numbers "What tells us it works" names
// (docs/design/launch/README.md, "Merge planner"): time from ready to
// merged (median and slowest 10%), test runs per merged pull request, and
// green trains that merged nothing. Get them again with
//
//	go test -v -run TestTrainStackTimes ./internal/sim
//
// A second train must make the wait shorter where test machines are free,
// and every good pull request merges either way.
func TestTrainStackTimes(t *testing.T) {
	t.Parallel()
	for _, breakOne := range []int{0, 12} {
		res := map[int]stackRun{}
		for _, most := range []int{1, config.AutoTrainsAtOnce} {
			r := runStack(t, stackParams{most: most, every: 5 * time.Minute, hours: 8, ciTime: 30 * time.Minute, size: config.DefaultTrainSize, breakOne: breakOne})
			res[most] = r
			t.Logf("%s, trains at once %d: %d merged, ready to merged median %s, slowest 10%% %s, test runs per merged pull request %.2f, green trains that merged nothing %d",
				failures(breakOne), most, r.merged, quantile(r.waits, 0.5), quantile(r.waits, 0.9), float64(r.runs)/float64(max(1, r.merged)), r.wasted)
			if want := 96 - countBreaking(96, breakOne); r.merged != want || r.leftUnseen != 0 {
				t.Errorf("failures 1 in %d, trains at once %d: %d merged, %d left; want %d merged", breakOne, most, r.merged, r.leftUnseen, want)
			}
		}
		one, two := res[1], res[config.AutoTrainsAtOnce]
		if m1, m2 := quantile(one.waits, 0.5), quantile(two.waits, 0.5); m2 >= m1 {
			t.Errorf("failures 1 in %d: median wait with 2 trains %s, with 1 %s; want shorter", breakOne, m2, m1)
		}
		if breakOne == 0 && two.wasted != 0 {
			t.Errorf("no failures, yet %d green trains merged nothing", two.wasted)
		}
	}
}

// failures says how often a pull request breaks CI, for the log.
func failures(breakOne int) string {
	if breakOne == 0 {
		return "no failures"
	}
	return fmt.Sprintf("1 pull request in %d breaks CI", breakOne)
}

// countBreaking is how many of pull requests 1 to n break CI in runStack
// with one in breakOne breaking.
func countBreaking(n, breakOne int) int {
	if breakOne == 0 {
		return 0
	}
	c := 0
	for i := 1; i <= n; i++ {
		if i%breakOne == breakOne/2 {
			c++
		}
	}
	return c
}

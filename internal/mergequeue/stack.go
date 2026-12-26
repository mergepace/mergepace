package mergequeue

import "slices"

// A second merge train on top of the first (#1170; docs/design/launch,
// "Merge planner"): while a train is tested, the next ready pull requests
// can be tested meanwhile, built on that train's head, so they test what the
// base branch will be once it lands. It merges only after the train under
// it merged in full and the base branch holds exactly those files (Land
// checks that its Base, the head of the train under it, is what the base
// branch holds); when the train under it ends in any other way, it ends
// too, and its pull requests keep their place in line.

// StackFacts are what decides whether one more train starts on top of the
// running ones: Trains running now, Most at once (merge.trains_at_once),
// Ready pull requests waiting outside every running train, test jobs
// queued on the code host now (JobsQueued, read when QueueKnown), and
// whether the first train is being split.
type StackFacts struct {
	Trains, Most, Ready, JobsQueued int
	QueueKnown, Splitting           bool
}

// MayStack says whether one more train may start on top of the running
// ones: at least one runs and fewer than Most do, 2 or more ready pull
// requests wait, the code host's queue of test jobs is known and empty (no
// test machine is taken away from the trains running), and the first train
// isn't being split. Anything not known says no.
func MayStack(f StackFacts) bool {
	return f.Trains >= 1 && f.Trains <= f.Most-1 && f.Ready >= 2 && f.QueueKnown && f.JobsQueued == 0 && !f.Splitting
}

// OutsideTrains is ready without the pull requests in runs (each train's
// pull requests, and the halves of a split still to test): what a train on
// top of them may hold.
func OutsideTrains(ready []Ready, runs ...Running) []Ready {
	return slices.DeleteFunc(slices.Clone(ready), func(r Ready) bool {
		return slices.ContainsFunc(runs, func(run Running) bool {
			return slices.ContainsFunc(run.AllPulls(), func(p TrainPull) bool { return p.Number == r.Number })
		})
	})
}

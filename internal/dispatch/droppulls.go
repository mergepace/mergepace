package dispatch

import "slices"

// DropPulls takes the pull requests gone says out of every list an agent is
// started from: to review, fix, continue, report checks for or merge. It is
// for the ones whose task another merged pull request did
// (route.Router.DoneElsewhere): a run on them is paid for and not needed.
func (f *RepoFacts) DropPulls(gone func(pr int) bool) {
	head := func(p PRHead) bool { return gone(p.PR) }
	for _, l := range []*[]PRHead{&f.WaitingReview, &f.WaitingKinds, &f.StartApproved, &f.ReadyToMerge} {
		*l = slices.DeleteFunc(*l, head)
	}
	f.ChangesRequested = slices.DeleteFunc(f.ChangesRequested, func(c ChangeRequest) bool { return gone(c.PR) })
	f.SendBack = slices.DeleteFunc(f.SendBack, func(c SendBack) bool { return gone(c.PR) })
	f.CIFailing = slices.DeleteFunc(f.CIFailing, func(c CIFailure) bool { return gone(c.PR) })
	f.Conflicts = slices.DeleteFunc(f.Conflicts, func(c Conflict) bool { return gone(c.PR) })
	f.ChecksMissing = slices.DeleteFunc(f.ChecksMissing, func(c ChecksMissing) bool { return gone(c.PR) })
}

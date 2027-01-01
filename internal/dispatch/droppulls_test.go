package dispatch

import "testing"

// A pull request whose task another one did gets no agent of any kind, and
// the others keep theirs.
func TestDropPullsStartsNothingForThem(t *testing.T) {
	t.Parallel()
	head := []PRHead{{PR: 1}, {PR: 2}}
	f := RepoFacts{WaitingReview: append([]PRHead(nil), head...), WaitingKinds: append([]PRHead(nil), head...),
		StartApproved: append([]PRHead(nil), head...), ReadyToMerge: append([]PRHead(nil), head...),
		ChangesRequested: []ChangeRequest{{PR: 1}, {PR: 2}}, SendBack: []SendBack{{PR: 1}, {PR: 2}},
		CIFailing: []CIFailure{{PR: 1}, {PR: 2}}, Conflicts: []Conflict{{PR: 1}, {PR: 2}}, ChecksMissing: []ChecksMissing{{PR: 1}, {PR: 2}}}
	f.DropPulls(func(pr int) bool { return pr == 1 })
	for name, l := range map[string][]PRHead{"review": f.WaitingReview, "kinds": f.WaitingKinds, "approved": f.StartApproved, "merge": f.ReadyToMerge} {
		if len(l) != 1 || l[0].PR != 2 {
			t.Errorf("%s: %+v, want only #2", name, l)
		}
	}
	if len(f.ChangesRequested) != 1 || f.ChangesRequested[0].PR != 2 || len(f.SendBack) != 1 || f.SendBack[0].PR != 2 ||
		len(f.CIFailing) != 1 || f.CIFailing[0].PR != 2 || len(f.Conflicts) != 1 || f.Conflicts[0].PR != 2 || len(f.ChecksMissing) != 1 || f.ChecksMissing[0].PR != 2 {
		t.Errorf("fixes left: %+v %+v %+v %+v %+v, want only #2 in each", f.ChangesRequested, f.SendBack, f.CIFailing, f.Conflicts, f.ChecksMissing)
	}
}

// With no connection that starts builders, a fix held for the pace keeps no
// place: nobody would take it.
func TestFixKeepsNoPlaceWithNoConnection(t *testing.T) {
	t.Parallel()
	f := oneChange()
	f.ActiveAgents, f.FixPaceReached = 3, true
	d := &decider{f: f, fixHeld: []string{"#70"}}
	if got := d.fixWaits(); len(got) != 1 {
		t.Fatalf("with a connection: %q, want #70", got)
	}
	d.f.Launchers = map[Role]int{RoleReviewer: 1}
	if got := d.fixWaits(); len(got) != 0 {
		t.Errorf("with none that starts builders: %q, want none", got)
	}
}

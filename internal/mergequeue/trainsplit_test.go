package mergequeue

import (
	"context"
	"slices"
	"testing"
)

func pulls(ns ...int) []TrainPull {
	out := make([]TrainPull, len(ns))
	for i, n := range ns {
		out[i] = TrainPull{Number: n, Head: sha(itoa(n))}
	}
	return out
}

func numbersOf(ps []TrainPull) []int {
	out := make([]int, len(ps))
	for i, p := range ps {
		out[i] = p.Number
	}
	return out
}

func itoa(n int) string { return string(rune('0'+n/10)) + string(rune('0'+n%10)) }

func TestHalve(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		in            []int
		first, second []int
	}{
		{[]int{1, 2, 3, 4, 5, 6}, []int{1, 2, 3}, []int{4, 5, 6}},
		{[]int{1, 2, 3}, []int{1, 2}, []int{3}},
		{[]int{1, 2}, []int{1}, []int{2}},
	} {
		in := pulls(c.in...)
		a, b := Halve(in)
		if !slices.Equal(numbersOf(a), c.first) || !slices.Equal(numbersOf(b), c.second) {
			t.Errorf("Halve(%v) = %v, %v", c.in, numbersOf(a), numbersOf(b))
		}
		a[0].Number = 99
		if in[0].Number == 99 {
			t.Error("Halve shares its argument")
		}
	}
}

// Red splits two or more in halves ahead of the halves waiting; a single
// pull request is tested once more with the check that failed; red on its
// retry it is blamed and the halves waiting go on. Green after a retry
// shows a flaky check; green otherwise, the halves go on.
func TestRedAndGreen(t *testing.T) {
	t.Parallel()
	r := Running{Number: 3, Pulls: pulls(1, 2, 3), Halves: [][]TrainPull{pulls(4, 5)}}
	n := r.Red("test", 0)
	if len(n.Halves) != 3 || !slices.Equal(numbersOf(n.Halves[0]), []int{1, 2}) || !slices.Equal(numbersOf(n.Halves[1]), []int{3}) ||
		!slices.Equal(numbersOf(n.Halves[2]), []int{4, 5}) || n.RetryCheck != "" || n.Blamed != nil {
		t.Fatalf("Red of three: %+v", n)
	}

	one := Running{Number: 4, Base: sha("ba5e"), Pulls: pulls(3), Halves: [][]TrainPull{pulls(4, 5)}}
	n = one.Red("lint", 0)
	if len(n.Halves) != 2 || !slices.Equal(numbersOf(n.Halves[0]), []int{3}) || n.RetryCheck != "lint" || n.Blamed != nil {
		t.Fatalf("Red of one: %+v", n)
	}
	if n.RetryBase != sha("ba5e") || n.RetryHead != pulls(3)[0].Head {
		t.Fatalf("Red of one doesn't keep the commits its run tested: %+v", n)
	}
	if n := one.Red("", 0); n.RetryCheck == "" {
		t.Error("a retry without a check's name isn't marked as a retry")
	}

	one.RetryCheck, one.RetryBase, one.RetryHead = "lint", sha("ba5e"), pulls(3)[0].Head
	n = one.Red("lint", 0)
	if n.Blamed == nil || n.Blamed.Number != 3 || n.Blamed.Check != "lint" || len(n.Halves) != 1 || n.RetryCheck != "" {
		t.Fatalf("Red of one on its retry: %+v", n)
	}
	if g := one.Green(); g.Flaky == nil || g.Flaky.Number != 3 || g.Flaky.Check != "lint" || len(g.Halves) != 1 {
		t.Fatalf("Green on a retry: %+v", g)
	}
	if g := r.Green(); g.Flaky != nil || len(g.Halves) != 1 {
		t.Fatalf("Green of a half: %+v", g)
	}
}

// A retry's pass shows a flaky check only when the retry tested the same
// commits as the failed first run (#6271): a pass on another base head, on
// another pull request head, or with no first commits saved (a retry saved
// before they were) says nothing about the first failure.
func TestGreenFlakyOnlyOnTheSameCommits(t *testing.T) {
	t.Parallel()
	same := Running{Number: 5, Base: sha("ba5e"), Pulls: pulls(3), RetryCheck: "test", RetryBase: sha("ba5e"), RetryHead: pulls(3)[0].Head}
	if g := same.Green(); g.Flaky == nil || g.Flaky.Number != 3 || g.Flaky.Check != "test" {
		t.Fatalf("a pass on the same commits: %+v", g)
	}
	for name, mod := range map[string]func(*Running){
		"another base":        func(r *Running) { r.Base = sha("ba5e2") },
		"another head":        func(r *Running) { r.Pulls = []TrainPull{{Number: 3, Head: sha("4e4")}} },
		"no first commits":    func(r *Running) { r.RetryBase, r.RetryHead = "", "" },
		"no first base":       func(r *Running) { r.RetryBase = "" },
		"short first commits": func(r *Running) { r.Base, r.RetryBase = "ba5e", "ba5e" },
		"not a retry":         func(r *Running) { r.RetryCheck = "" },
		"two pull requests":   func(r *Running) { r.Pulls = pulls(3, 4) },
	} {
		r := same
		mod(&r)
		if g := r.Green(); g.Flaky != nil {
			t.Errorf("%s: a pass shows a flaky check: %+v", name, g.Flaky)
		}
	}
}

func TestWaitingAndWithout(t *testing.T) {
	t.Parallel()
	r := Running{Pulls: pulls(1), Halves: [][]TrainPull{pulls(2, 3), pulls(4)}}
	if _, ok := r.Waiting(1); ok {
		t.Error("the pull request testing now counts as waiting")
	}
	if p, ok := r.Waiting(3); !ok || p.Head != sha(itoa(3)) {
		t.Errorf("Waiting(3) = %+v, %v", p, ok)
	}
	if !r.Moved(4, sha("ff")) || r.Moved(4, sha(itoa(4))) || r.Moved(9, sha("ff")) {
		t.Error("Moved doesn't see a half still to test")
	}
	if got := numbersOf(r.AllPulls()); !slices.Equal(got, []int{1, 2, 3, 4}) {
		t.Errorf("AllPulls = %v", got)
	}
	w := Without(r.Halves, 4)
	if len(w) != 1 || !slices.Equal(numbersOf(w[0]), []int{2, 3}) || len(r.Halves) != 2 {
		t.Errorf("Without(4) = %v (halves now %v)", w, r.Halves)
	}
}

// BuildHalf tests a single pull request too; one that conflicts now is
// left out with its fix start; none left deletes the branch. Blame gives
// the reason "failed in train: <check>".
func TestBuildHalf(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := trainFake(Ready{Number: 1, Head: sha(itoa(1)), Files: []string{"a"}}, Ready{Number: 2, Head: sha(itoa(2)), Files: []string{"a"}})
	var fixes []string
	tr := Train{Host: f, Fix: func(_ context.Context, pr int, why string) { fixes = append(fixes, itoa(pr)+" "+why) }}
	b, err := tr.BuildHalf(ctx, "r1", 5, sha("ba5e"), pulls(1))
	if err != nil || b.Branch != "mergepace/train/5" || len(b.Pulls) != 1 {
		t.Fatalf("a half of one: %+v %v", b, err)
	}
	half := b.Half("main", t0, [][]TrainPull{pulls(2)}, "test", Running{Number: 4, SplitOf: 1, Blamed: []Blamed{{TrainPull: pulls(9)[0], Check: "x"}},
		RetryBase: sha("f1257"), RetryHead: pulls(1)[0].Head})
	if half.RetryCheck != "test" || half.SplitOf != 1 || len(half.Halves) != 1 || len(half.Blamed) != 1 || half.Pulls[0].After != b.Head {
		t.Errorf("Half = %+v", half)
	}
	if half.RetryBase != sha("f1257") || half.RetryHead != pulls(1)[0].Head {
		t.Errorf("a retry doesn't carry the commits its first run tested: %+v", half)
	}
	if h := b.Half("main", t0, nil, "", Running{Number: 4, RetryBase: sha("f1257"), RetryHead: pulls(1)[0].Head}); h.SplitOf != 4 || h.RetryBase != "" || h.RetryHead != "" {
		t.Errorf("the first half (not a retry): %+v, want SplitOf 4 and no first commits", h)
	}
	b, err = tr.BuildHalf(ctx, "r1", 6, sha("ba5e"), pulls(1, 2))
	if err != nil || len(b.Pulls) != 1 || len(b.Left) != 1 || !slices.Equal(fixes, []string{"02 conflicts with the train (~1)"}) {
		t.Fatalf("a conflicting half: %+v %v %q", b, err, fixes)
	}
	if _, err := tr.BuildHalf(ctx, "r1", 7, "main", pulls(1)); err == nil {
		t.Error("built from a base that isn't an exact SHA")
	}
	if _, err := tr.BuildHalf(ctx, "r1", 7, sha("ba5e"), nil); err == nil {
		t.Error("built an empty half")
	}
	if _, err := (Train{Host: noTrainHost{f}}).BuildHalf(ctx, "r1", 7, sha("ba5e"), pulls(1)); err == nil {
		t.Error("built on a host without trains")
	}
	fixes = nil
	tr.Blame(ctx, Blamed{TrainPull: pulls(3)[0], Check: "test"})
	if !slices.Equal(fixes, []string{"03 failed in train: test"}) {
		t.Errorf("Blame's fix start %q", fixes)
	}
}

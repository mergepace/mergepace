package mergequeue

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/codehost/codehosttest"
)

// sha is a made-up full SHA ending in s.
func sha(s string) string { return strings.Repeat("0", 40-len(s)) + s }

var t0 = time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)

// trainFake is a made-up host with repository r1 and open changes, one per
// ready pull request, each touching the given files.
func trainFake(rs ...Ready) *codehosttest.Fake {
	f := codehosttest.NewFake()
	f.AddRepo("r1", "acme/app")
	for _, r := range rs {
		f.AddChange("r1", r.Number, r.Head, codehost.Files{Paths: r.Files})
	}
	return f
}

func TestTrainSpec(t *testing.T) {
	t.Parallel()
	s := Train{}.Spec()
	if err := s.Check(); err != nil || s.Area != Area || s.Name != TrainName || (Train{}).Name() != s.Name {
		t.Fatalf("Spec = %+v, %v", s, err)
	}
	if TrainBranch(7) != "mergepace/train/7" {
		t.Errorf("TrainBranch(7) = %q", TrainBranch(7))
	}
}

func TestOldestReady(t *testing.T) {
	t.Parallel()
	in := []Ready{{Number: 3, Since: t0}, {Number: 1, Since: t0.Add(time.Minute)}, {Number: 2, Since: t0}}
	got := OldestReady(in)
	var nums []int
	for _, r := range got {
		nums = append(nums, r.Number)
	}
	if !slices.Equal(nums, []int{2, 3, 1}) {
		t.Errorf("order = %v, want oldest ready first, then the lower number", nums)
	}
	if in[0].Number != 3 {
		t.Error("OldestReady changed its argument")
	}
}

func TestTrainBuildsInOrderUpToSize(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rs := []Ready{
		{Number: 4, Head: sha("4"), Since: t0.Add(3 * time.Minute), Files: []string{"d"}},
		{Number: 1, Head: sha("1"), Since: t0, Files: []string{"a"}},
		{Number: 2, Head: sha("2"), Since: t0.Add(time.Minute), Files: []string{"b"}},
		{Number: 3, Head: sha("3"), Since: t0.Add(2 * time.Minute), Files: []string{"c"}},
	}
	f := trainFake(rs...)
	b, err := Train{Host: f}.Build(ctx, "r1", 5, sha("ba5e"), 3, rs)
	if err != nil {
		t.Fatal(err)
	}
	head, merged, ok := f.Branch("r1", "mergepace/train/5")
	if !ok || b.Branch != "mergepace/train/5" || b.Head != head || b.Base != sha("ba5e") {
		t.Fatalf("built %+v; branch head %q, %v", b, head, ok)
	}
	if want := []string{sha("1"), sha("2"), sha("3")}; !slices.Equal(merged, want) {
		t.Errorf("the branch holds %v, want the three oldest ready heads in order %v", merged, want)
	}
	if len(b.Pulls) != 3 || len(b.Left) != 0 {
		t.Errorf("pulls %v left %v", b.Pulls, b.Left)
	}

	// A replaced order (#4632's ranking) is followed.
	f = trainFake(rs...)
	newest := func(in []Ready) []Ready { out := OldestReady(in); slices.Reverse(out); return out }
	if _, err := (Train{Host: f, Order: newest}).Build(ctx, "r1", 6, sha("ba5e"), 2, rs); err != nil {
		t.Fatal(err)
	}
	if _, merged, _ := f.Branch("r1", "mergepace/train/6"); !slices.Equal(merged, []string{sha("4"), sha("3")}) {
		t.Errorf("with another order the branch holds %v", merged)
	}
}

func TestTrainLeavesOutAConflictWithAFixStart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rs := []Ready{
		{Number: 10, Head: sha("a"), Since: t0, Files: []string{"x.go"}},
		{Number: 11, Head: sha("b"), Since: t0.Add(time.Minute), Files: []string{"y.go", "x.go"}},
		{Number: 12, Head: sha("c"), Since: t0.Add(2 * time.Minute), Files: []string{"z.go"}},
	}
	f := trainFake(rs...)
	type fix struct {
		pr  int
		why string
	}
	var fixes []fix
	tr := Train{Host: f, Fix: func(_ context.Context, pr int, why string) { fixes = append(fixes, fix{pr, why}) }}
	b, err := tr.Build(ctx, "r1", 1, sha("ba5e"), 6, rs)
	if err != nil {
		t.Fatal(err)
	}
	if _, merged, _ := f.Branch("r1", b.Branch); !slices.Equal(merged, []string{sha("a"), sha("c")}) {
		t.Errorf("the branch holds %v, want #10 and #12 only", merged)
	}
	if len(b.Left) != 1 || b.Left[0].Number != 11 || b.Left[0].With != 10 {
		t.Fatalf("left %+v, want #11 left out for #10", b.Left)
	}
	want := []fix{{11, "conflicts with ~10 in the train"}}
	if !slices.Equal(fixes, want) {
		t.Errorf("fix starts %+v, want %+v (the host's own way of writing a number)", fixes, want)
	}
}

func TestTrainLeftWords(t *testing.T) {
	t.Parallel()
	tr := Train{Host: codehosttest.NewFake()}
	r := Ready{Number: 9, Files: []string{"q"}}
	if l := tr.left(r, nil); l.With != 0 || l.Why != "conflicts with the base branch" {
		t.Errorf("an empty train: %+v", l)
	}
	in := []Ready{{Number: 1, Files: []string{"a"}}, {Number: 2}}
	if l := tr.left(r, in); l.With != 0 || l.Why != "conflicts with the train (~1, ~2)" {
		t.Errorf("no shared file: %+v", l)
	}
}

func TestTrainOfOneIsNoTrain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rs := []Ready{
		{Number: 1, Head: sha("1"), Since: t0, Files: []string{"a"}},
		{Number: 2, Head: sha("2"), Since: t0.Add(time.Minute), Files: []string{"a"}},
	}
	f := trainFake(rs...)
	var fixed []int
	b, err := Train{Host: f, Fix: func(_ context.Context, pr int, _ string) { fixed = append(fixed, pr) }}.Build(ctx, "r1", 2, sha("ba5e"), 6, rs)
	if err != nil {
		t.Fatal(err)
	}
	if b.Branch != "" || b.Head != sha("ba5e") || len(b.Pulls) != 1 || !slices.Equal(fixed, []int{2}) {
		t.Errorf("built %+v, fixed %v: want no train, #2 sent to be fixed", b, fixed)
	}
	if _, _, ok := f.Branch("r1", "mergepace/train/2"); ok {
		t.Error("the branch of a train of one was left behind")
	}
}

// failHost fails MergeInto with err after making the branch.
type failHost struct {
	*codehosttest.Fake
	err error
}

func (h failHost) MergeInto(context.Context, string, string, string) (string, error) {
	return "", h.err
}

// noTrainHost can't build a train.
type noTrainHost struct {
	*codehosttest.Fake
}

func (noTrainHost) Caps() codehost.Caps { return codehost.Caps{codehost.CapMerge: true} }

func TestTrainRefuses(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	two := []Ready{{Number: 1, Head: sha("1")}, {Number: 2, Head: sha("2")}}
	f := trainFake(two...)

	if _, err := (Train{Host: noTrainHost{f}}).Build(ctx, "r1", 1, sha("b"), 6, two); !errors.Is(err, codehost.ErrUnsupported) {
		t.Errorf("a host without trains: %v, want ErrUnsupported", err)
	}
	for _, size := range []int{1, 21} {
		if _, err := (Train{Host: f}).Build(ctx, "r1", 1, sha("b"), size, two); !errors.Is(err, ErrBadSize) {
			t.Errorf("size %d: %v, want ErrBadSize", size, err)
		}
	}
	if _, err := (Train{Host: f}).Build(ctx, "r1", 1, "main", 6, two); err == nil {
		t.Error("a base that isn't an exact commit was taken")
	}
	// Heads that aren't exact never go in: one exact head is too few.
	loose := []Ready{{Number: 1, Head: sha("1")}, {Number: 2, Head: "feature"}}
	if _, err := (Train{Host: f}).Build(ctx, "r1", 1, sha("b"), 6, loose); !errors.Is(err, ErrTooFew) {
		t.Errorf("one exact head: %v, want ErrTooFew", err)
	}
	if _, _, ok := f.Branch("r1", "mergepace/train/1"); ok {
		t.Error("a refused train made a branch")
	}

	boom := errors.New("host down")
	if _, err := (Train{Host: failHost{f, boom}}).Build(ctx, "r1", 3, sha("b"), 6, two); !errors.Is(err, boom) {
		t.Errorf("a host error: %v, want it returned", err)
	}
	if _, _, ok := f.Branch("r1", "mergepace/train/3"); ok {
		t.Error("a failed train's branch was left behind")
	}
}

// readyN is n ready pull requests, #1 to #n, ready in that order, each
// changing its own file; the files of the ones in clash are "x" instead.
func readyN(n int, clash ...int) []Ready {
	var rs []Ready
	for i := 1; i <= n; i++ {
		file := "f" + itoa(i)
		if slices.Contains(clash, i) {
			file = "x"
		}
		rs = append(rs, Ready{Number: i, Head: sha(itoa(i)), Since: t0.Add(time.Duration(i) * time.Minute), Files: []string{file}})
	}
	return rs
}

// A train starts CI once (#1168), however many pull requests it holds and
// whichever conflict: the branch and its merges start none, and the one
// start comes after the last pull request in line was tried, on the
// branch's head.
func TestOneCIStartPerTrain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, c := range []struct {
		name  string
		ready []Ready
		size  int
		pulls int
	}{
		{"2 pull requests", readyN(2), 6, 2},
		{"6 pull requests", readyN(6), 6, 6},
		{"the last one conflicts", readyN(6, 1, 6), 6, 5},
		{"more ready than fit", readyN(8), 6, 6},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := trainFake(c.ready...)
			b, err := Train{Host: f}.Build(ctx, "r1", 1, sha("ba5e"), c.size, c.ready)
			if err != nil || len(b.Pulls) != c.pulls {
				t.Fatalf("built %+v, %v; want %d pull requests", b, err, c.pulls)
			}
			oneStart(t, f, b)
		})
	}
	for _, c := range []struct {
		name  string
		pulls []TrainPull
	}{
		{"a half", pulls(1, 2, 3)},
		{"one tested alone", pulls(4)},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := trainFake(readyN(4)...)
			for i := range c.pulls {
				c.pulls[i].Head = sha(itoa(c.pulls[i].Number))
			}
			b, err := Train{Host: f}.BuildHalf(ctx, "r1", 1, sha("ba5e"), c.pulls)
			if err != nil || len(b.Pulls) != len(c.pulls) {
				t.Fatalf("built %+v, %v", b, err)
			}
			oneStart(t, f, b)
		})
	}
	t.Run("a train of one starts none", func(t *testing.T) {
		t.Parallel()
		rs := readyN(2, 1, 2)
		f := trainFake(rs...)
		if b, err := (Train{Host: f}).Build(ctx, "r1", 1, sha("ba5e"), 6, rs); err != nil || b.Branch != "" {
			t.Fatalf("built %+v, %v", b, err)
		}
		if n := f.CIStarts("r1", TrainBranch(1)); n != 0 {
			t.Errorf("%d CI starts, want none", n)
		}
	})
}

// oneStart checks that b's branch started CI exactly once, on the commit
// b says CI tests, and that each step stays the commit right after its
// pull request merged in.
func oneStart(t *testing.T, f *codehosttest.Fake, b Built) {
	t.Helper()
	if n := f.CIStarts("r1", b.Branch); n != 1 {
		t.Errorf("%s started CI %d times, want once", b.Branch, n)
	}
	head, merged, ok := f.Branch("r1", b.Branch)
	if !ok || head != b.Head {
		t.Errorf("the branch's head %q (%v), want the commit CI tests %q", head, ok, b.Head)
	}
	if len(b.Steps) != len(b.Pulls) || len(merged) != len(b.Pulls) {
		t.Errorf("steps %v for pulls %v, merged %v", b.Steps, b.Pulls, merged)
	}
	if same, err := f.SameTree(context.Background(), "r1", b.Head, b.Steps[len(b.Steps)-1]); err != nil || !same {
		t.Errorf("the commit CI tests holds other files than the last step: %v, %v", same, err)
	}
}

// startFailHost fails StartCI with err.
type startFailHost struct {
	*codehosttest.Fake
	err error
}

func (h startFailHost) StartCI(context.Context, string, string, string) (string, error) {
	return "", h.err
}

// A train whose CI can't start is no train: the error comes back and the
// branch is deleted, for a whole train and for a half.
func TestTrainCIStartFails(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	boom := errors.New("host down")
	rs := readyN(2)
	f := trainFake(rs...)
	h := startFailHost{f, boom}
	if _, err := (Train{Host: h}).Build(ctx, "r1", 1, sha("ba5e"), 6, rs); !errors.Is(err, boom) {
		t.Errorf("Build: %v, want the host's error", err)
	}
	if _, err := (Train{Host: h}).BuildHalf(ctx, "r1", 2, sha("ba5e"), []TrainPull{{Number: 1, Head: sha("1")}}); !errors.Is(err, boom) {
		t.Errorf("BuildHalf: %v, want the host's error", err)
	}
	if _, err := (Train{Host: startFailHost{f, nil}}).Build(ctx, "r1", 3, sha("ba5e"), 6, rs); err == nil {
		t.Error("a start that names no commit was taken")
	}
	for _, n := range []int{1, 2, 3} {
		if _, _, ok := f.Branch("r1", TrainBranch(n)); ok {
			t.Errorf("%s was left behind", TrainBranch(n))
		}
	}
}

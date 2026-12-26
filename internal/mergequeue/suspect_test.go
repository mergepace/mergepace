package mergequeue

import (
	"context"
	"slices"
	"testing"
)

// withFiles is pulls ns, pull request n changing files[n].
func withFiles(files map[int][]string, ns ...int) []TrainPull {
	ps := pulls(ns...)
	for i := range ps {
		ps[i].Files = files[ps[i].Number]
	}
	return ps
}

// Suspect names the one pull request that changes a failed test's file;
// only when none does, the one that changes a file in its folder; two
// matches, no file named, or a pull request whose files aren't known give
// 0.
func TestSuspect(t *testing.T) {
	t.Parallel()
	files := map[int][]string{
		1: {"api/users.go"},
		2: {"web/login.go", "web/login_test.go"},
		3: {"store/db.go"},
		4: {"web/page.go"},
		5: {"docs/a.md"},
	}
	for _, c := range []struct {
		name  string
		pulls []TrainPull
		fs    []Failure
		want  int
	}{
		{"one file match", withFiles(files, 1, 2, 3, 4), []Failure{{Job: "test", Test: "TestLogin", File: "web/login_test.go"}}, 2},
		{"file only by name", withFiles(files, 1, 2, 3), []Failure{{Job: "test", Test: "TestLogin", File: "login_test.go"}}, 2},
		{"a file match wins over a folder match", withFiles(files, 1, 2, 4), []Failure{{Job: "test", File: "./web/login_test.go"}}, 2},
		{"one folder match", withFiles(files, 1, 3, 4, 5), []Failure{{Job: "test", Test: "TestPage", File: "web/page_test.go"}}, 4},
		{"two folder matches", withFiles(files, 2, 3, 4), []Failure{{Job: "test", File: "web/other_test.go"}}, 0},
		{"two file matches", withFiles(files, 1, 2, 3), []Failure{{Job: "test", File: "web/login_test.go"}, {Job: "test", File: "api/users.go"}}, 0},
		{"no file known", withFiles(files, 1, 2, 3), []Failure{{Job: "test", Test: "TestLogin"}}, 0},
		{"no failure", withFiles(files, 1, 2, 3), nil, 0},
		{"no match", withFiles(files, 1, 3), []Failure{{Job: "test", File: "web/login_test.go"}}, 0},
		{"a pull request's files unknown", append(withFiles(files, 1, 2), TrainPull{Number: 9}), []Failure{{Job: "test", File: "web/login_test.go"}}, 0},
		{"only one pull request", withFiles(files, 2), []Failure{{Job: "test", File: "web/login_test.go"}}, 0},
		{"a bare name names no folder", withFiles(files, 1, 4), []Failure{{Job: "test", File: "login_test.go"}}, 0},
	} {
		if got := Suspect(c.pulls, c.fs); got != c.want {
			t.Errorf("%s: Suspect = %d, want %d", c.name, got, c.want)
		}
	}
}

// A train runs again only when every failure is a known flaky test, or a
// job that named no test and lost its machine; one unknown failure, or no
// failure known, says no.
func TestRunAgain(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		fs   []Failure
		want bool
	}{
		{"all known", []Failure{{Job: "test", Test: "TestA", KnownFlaky: true}, {Job: "lint", MachineLost: true}}, true},
		{"one unknown", []Failure{{Job: "test", Test: "TestA", KnownFlaky: true}, {Job: "test", Test: "TestB"}}, false},
		{"a lost machine that named a test", []Failure{{Job: "test", Test: "TestB", MachineLost: true}}, false},
		{"none", nil, false},
	} {
		if got := RunAgain(c.fs); got != c.want {
			t.Errorf("%s: RunAgain = %v, want %v", c.name, got, c.want)
		}
	}
}

// With a suspect, a red train of 6 tests the other 5 together first and
// the suspect alone after them, before the halves already waiting; a
// suspect that isn't in the train splits in halves as before.
func TestRedWithSuspect(t *testing.T) {
	t.Parallel()
	r := Running{Number: 1, Pulls: pulls(1, 2, 3, 4, 5, 6), Halves: [][]TrainPull{pulls(7)}}
	n := r.Red("test", 4)
	if len(n.Halves) != 3 || !slices.Equal(numbersOf(n.Halves[0]), []int{1, 2, 3, 5, 6}) ||
		!slices.Equal(numbersOf(n.Halves[1]), []int{4}) || !slices.Equal(numbersOf(n.Halves[2]), []int{7}) ||
		n.RetryCheck != "" || n.Blamed != nil {
		t.Fatalf("Red with the suspect 4th: %+v", n)
	}
	if r.Pulls[3].Number != 4 || len(r.Pulls) != 6 {
		t.Fatalf("Red changed the train: %v", numbersOf(r.Pulls))
	}
	if n := r.Red("test", 9); !slices.Equal(numbersOf(n.Halves[0]), []int{1, 2, 3}) || !slices.Equal(numbersOf(n.Halves[1]), []int{4, 5, 6}) {
		t.Fatalf("Red with a suspect not in the train: %+v", n)
	}
}

// A wrong guess is never blamed: the suspect, tested alone after the
// others, passes and merges, with nothing blamed and nothing flaky shown.
func TestWrongGuessNotBlamed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var rs []Ready
	for n := 1; n <= 3; n++ {
		rs = append(rs, Ready{Number: n, Head: sha(itoa(n)), Files: []string{"f" + itoa(n)}})
	}
	f := trainFake(rs...)
	b, err := Train{Host: f}.Build(ctx, "r1", 1, sha("ba5e"), 6, rs)
	if err != nil || len(b.Pulls) != 3 {
		t.Fatalf("built %+v, %v", b, err)
	}
	red := b.Running("main", t0)
	n := red.Red("test", 2)
	if !slices.Equal(numbersOf(n.Halves[0]), []int{1, 3}) || !slices.Equal(numbersOf(n.Halves[1]), []int{2}) {
		t.Fatalf("halves %+v", n.Halves)
	}
	// The others are tested first; the suspect alone after them.
	h, err := Train{Host: f}.BuildHalf(ctx, "r1", 2, sha("ba5e"), n.Halves[1])
	if err != nil || h.Branch == "" {
		t.Fatalf("the suspect's half: %+v, %v", h, err)
	}
	alone := h.Half("main", t0, nil, n.RetryCheck, red)
	if alone.RetryCheck != "" || alone.RanAgain {
		t.Fatalf("the suspect alone counts as a retry: %+v", alone)
	}
	l := &baseLander{f: f, head: sha("ba5e")}
	got := Train{Host: f}.Land(ctx, "r1", alone, true, l)
	if got.Stop != StopNone || !slices.Equal(l.merged, []int{2}) {
		t.Fatalf("the suspect didn't merge: %+v, merged %v", got, l.merged)
	}
	if g := alone.Green(); g.Blamed != nil || g.Flaky != nil || len(alone.Blamed) != 0 {
		t.Fatalf("the suspect passed alone, yet: %+v %+v", g, alone.Blamed)
	}
}

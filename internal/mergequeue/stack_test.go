package mergequeue

import (
	"slices"
	"testing"
)

// One row for each condition MayStack checks (#1170).
func TestMayStack(t *testing.T) {
	t.Parallel()
	ok := StackFacts{Trains: 1, Most: 2, Ready: 2, QueueKnown: true}
	for _, c := range []struct {
		name string
		edit func(*StackFacts)
		want bool
	}{
		{"one train, two ready, machines free", func(*StackFacts) {}, true},
		{"no train runs", func(f *StackFacts) { f.Trains = 0 }, false},
		{"as many trains as allowed", func(f *StackFacts) { f.Trains = 2 }, false},
		{"one at a time", func(f *StackFacts) { f.Most = 1 }, false},
		{"three of four", func(f *StackFacts) { f.Trains, f.Most = 3, 4 }, true},
		{"one ready", func(f *StackFacts) { f.Ready = 1 }, false},
		{"a test job queued", func(f *StackFacts) { f.JobsQueued = 1 }, false},
		{"the queue unread", func(f *StackFacts) { f.QueueKnown = false }, false},
		{"the first train being split", func(f *StackFacts) { f.Splitting = true }, false},
	} {
		f := ok
		c.edit(&f)
		if got := MayStack(f); got != c.want {
			t.Errorf("%s: MayStack(%+v) = %v, want %v", c.name, f, got, c.want)
		}
	}
}

// A train on top holds only pull requests outside every running train,
// the halves of a split still to test included.
func TestOutsideTrains(t *testing.T) {
	t.Parallel()
	var ready []Ready
	for n := 1; n <= 6; n++ {
		ready = append(ready, Ready{Number: n})
	}
	first := Running{Pulls: []TrainPull{{Number: 1}, {Number: 2}}, Halves: [][]TrainPull{{{Number: 3}}}}
	second := Running{Pulls: []TrainPull{{Number: 5}}}
	var got []int
	for _, r := range OutsideTrains(ready, first, second) {
		got = append(got, r.Number)
	}
	if !slices.Equal(got, []int{4, 6}) {
		t.Errorf("outside the trains: %v, want 4 and 6", got)
	}
	if len(ready) != 6 {
		t.Error("ready was changed")
	}
}

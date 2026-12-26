package mergequeue

import (
	"slices"
	"testing"
	"time"
)

func orderNumbers(rs []Ready) []int {
	var n []int
	for _, r := range rs {
		n = append(n, r.Number)
	}
	return n
}

// A train ranks its pull requests with Before, and leaves its argument as
// it was.
func TestLineOrder(t *testing.T) {
	t.Parallel()
	in := []Ready{
		{Number: 1, Since: ago(10 * time.Minute)},
		{Number: 2, Since: ago(70 * time.Minute)},
		{Number: 3, Since: ago(2 * time.Minute), Waiting: 6},
		{Number: 4, Since: ago(time.Minute), Security: true},
		{Number: 5, Since: ago(3 * time.Minute), Waiting: 2},
	}
	orig := slices.Clone(in)
	got := orderNumbers(LineOrder(lineNow, time.Hour)(in))
	if want := []int{4, 2, 3, 5, 1}; !slices.Equal(got, want) {
		t.Fatalf("order = %v, want %v", got, want)
	}
	if !slices.EqualFunc(in, orig, func(a, b Ready) bool { return a.Number == b.Number }) {
		t.Fatalf("argument changed: %v", orderNumbers(in))
	}
}

// With nothing else known, the train goes oldest first.
func TestLineOrderEqualKeepsOldest(t *testing.T) {
	t.Parallel()
	in := []Ready{{Number: 9, Since: ago(time.Minute)}, {Number: 8, Since: ago(2 * time.Minute)}, {Number: 7, Since: ago(2 * time.Minute)}}
	if got, want := orderNumbers(LineOrder(lineNow, time.Hour)(in)), orderNumbers(OldestReady(in)); !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

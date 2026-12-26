package approvals

import (
	"fmt"
	"slices"
	"testing"
)

func TestStandingRequests(t *testing.T) {
	t.Parallel()

	ask := func(l string) CommentVerdict { return CommentVerdict{Login: l, Asks: true} }
	ok := func(l string) CommentVerdict { return CommentVerdict{Login: l} }
	for _, c := range []struct {
		name string
		vs   []CommentVerdict
		want []int
	}{
		{"nothing", nil, nil},
		{"one request", []CommentVerdict{ask("rev")}, []int{0}},
		{"someone else's approval doesn't lift it", []CommentVerdict{ask("rev"), ok("rev2")}, []int{0}},
		{"their own approval lifts it", []CommentVerdict{ask("rev"), ok("rev")}, nil},
		{"one account's agents are that account", []CommentVerdict{ask("Rev"), ok("rev")}, nil},
		{"asked again after approving", []CommentVerdict{ask("rev"), ok("rev"), ask("rev")}, []int{2}},
		{"two people ask, one withdraws", []CommentVerdict{ask("a"), ask("b"), ok("a")}, []int{1}},
		{"newest first", []CommentVerdict{ask("a"), ok("c"), ask("b")}, []int{2, 0}},
		{"no author counts for nothing", []CommentVerdict{ask(" "), ok("")}, nil},
	} {
		if got := StandingRequests(c.vs); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// It only gets stricter (#37): every list of verdicts the old rule held
// ("the newest verdict, whoever wrote it, wins") still holds, for every
// list of up to five verdicts by three accounts.
func TestStandingRequestsOnlyStricter(t *testing.T) {
	t.Parallel()

	var all [][]CommentVerdict
	var grow func(vs []CommentVerdict)
	grow = func(vs []CommentVerdict) {
		all = append(all, vs)
		if len(vs) == 5 {
			return
		}
		for _, l := range []string{"a", "b", "C"} {
			for _, asks := range []bool{false, true} {
				grow(append(slices.Clip(vs), CommentVerdict{Login: l, Asks: asks}))
			}
		}
	}
	grow(nil)
	looser, stricter := 0, 0
	for _, vs := range all {
		old := len(vs) > 0 && vs[len(vs)-1].Asks
		now := len(StandingRequests(vs)) > 0
		switch {
		case old && !now:
			looser++
			if looser == 1 {
				t.Errorf("held before, not now: %s", fmt.Sprint(vs))
			}
		case now && !old:
			stricter++
		}
	}
	if looser > 0 {
		t.Fatalf("%d lists no longer held", looser)
	}
	if stricter == 0 {
		t.Fatal("no list is held now that wasn't before: the rule didn't change")
	}
}

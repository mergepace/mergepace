package route

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/pace"
)

// Status.FixPaceReached says what claim_task would: refused with
// pace_reached once the claims reach the target (#6493).
func TestStatusFixPaceReachedMatchesClaim(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newRouter(t, baseFake())
	r.Config.Pace.MaxAgents = 2
	r.Config.Pace.MinAgents = 1
	st, err := r.Status(ctx, "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	if st.FixPaceReached {
		t.Fatalf("no agents working: fix pace reached, target %d", st.Target)
	}
	if st.ClaimRoom != 2 {
		t.Errorf("no agents working, at most 2: room for %d claims, want 2", st.ClaimRoom)
	}
	grantWorkingAgents(t, r, 2)
	st, err = r.Status(ctx, "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	if !st.FixPaceReached {
		t.Errorf("2 agents at the most of 2: fix pace not reached (target %d, %s)", st.Target, st.PaceReason)
	}
	res, err := r.Claim(ctx, "acme/app", "builder-9", "#9", []string{"other/**"})
	if err != nil || res.Why != PaceReached {
		t.Errorf("claim = %+v, %v: want %s, the same answer", res, err, PaceReached)
	}
}

// grantWorkingAgents gives n agents a claim each, on files of their own.
func grantWorkingAgents(t *testing.T, r *Router, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		path := fmt.Sprintf("agentdir%d/**", i)
		if _, err := r.Leases.Grant("acme/app", fmt.Sprintf("worker-%d", i), fmt.Sprintf("#%d", 200+i), []string{path}, time.Hour, now); err != nil {
			t.Fatal(err)
		}
	}
}

// ClaimRoom counts the claims that would be granted one after the other:
// the target rises with each one while merging is on time, and stays while
// pull requests pile up.
func TestClaimRoom(t *testing.T) {
	t.Parallel()
	lim := pace.Limits{TargetMergeHours: 4, Min: 3, Max: 10}
	for name, c := range map[string]struct {
		current int
		sig     pace.Signals
		want    int
	}{
		"rises to the most":       {current: 2, want: 8},
		"piling up, below fewest": {current: 2, sig: pace.Signals{OpenPulls: 40}, want: 1},
		"piling up, at fewest":    {current: 3, sig: pace.Signals{OpenPulls: 40}},
		"at the most":             {current: 10},
		"a red main stops none":   {current: 9, sig: pace.Signals{MainRed: true}, want: 1},
	} {
		if got := claimRoom(c.current, c.sig, lim); got != c.want {
			t.Errorf("%s: room %d, want %d", name, got, c.want)
		}
	}
	if got := claimRoom(0, pace.Signals{}, pace.Limits{Max: 1000}); got != MaxClaimRoom {
		t.Errorf("room %d, want at most %d", got, MaxClaimRoom)
	}
}

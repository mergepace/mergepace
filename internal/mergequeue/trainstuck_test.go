package mergequeue

import (
	"strings"
	"testing"
	"time"
)

// A train testing far longer than its tests take is stuck, with what
// happens next; one testing a short while, or shorter than twice the usual
// time, isn't.
func TestStuckTesting(t *testing.T) {
	t.Parallel()
	at := time.Date(2027, 1, 2, 14, 30, 0, 0, time.UTC)
	r := Running{Number: 4, Branch: "mergepace/train/4", Started: at, Pulls: []TrainPull{{Number: 1}, {Number: 2}}}
	ends := at.Add(6 * time.Hour)
	if _, _, stuck := r.StuckTesting(0, ends, at.Add(StuckAfter-time.Second)); stuck {
		t.Error("stuck before StuckAfter")
	}
	if _, _, stuck := r.StuckTesting(20*time.Minute, ends, at.Add(39*time.Minute)); stuck {
		t.Error("stuck before twice the usual time")
	}
	why, fix, stuck := r.StuckTesting(20*time.Minute, ends, at.Add(48*time.Minute))
	if !stuck {
		t.Fatal("not stuck after 48 minutes, usually 20")
	}
	if want := "#1 and #2 have been tested together for 48 min, much longer than their tests usually take (20 min)"; !strings.HasPrefix(why, want) {
		t.Errorf("why %q, want it to start %q", why, want)
	}
	for _, want := range []string{"reads their tests again by itself", "stop waiting for it at 15:30 UTC", "ends by itself at 20:30 UTC", "mergepace/train/4"} {
		if !strings.Contains(fix, want) {
			t.Errorf("fix %q doesn't say %q", fix, want)
		}
	}
	// After an hour nothing waits for it any more.
	if _, fix, _ := r.StuckTesting(0, ends, at.Add(2*time.Hour)); !strings.Contains(fix, "no longer wait for it") {
		t.Errorf("fix %q after two hours", fix)
	}
	one := Running{Started: at, Pulls: []TrainPull{{Number: 7}}}
	if why, _, _ := one.StuckTesting(0, time.Time{}, at.Add(time.Hour)); !strings.HasPrefix(why, "#7 has been tested together") {
		t.Errorf("why %q for one pull request", why)
	}
}

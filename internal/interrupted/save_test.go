package interrupted

import (
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/savework"
)

// A last save only ever makes starts wait, and a reset it can't vouch for
// never longer than a stop with none does, or a day at a time (#1472).
func TestHoldFromSave(t *testing.T) {
	t.Parallel()
	lines := func(start, why, resets string) savework.Stop {
		return savework.Parse("Saved work\n\n" + savework.LineStart + ": " + start + "\n" + savework.LineStopped + ": " + why + "\n" + savework.LineResetsAt + ": " + resets + "\n")
	}
	at := func(d time.Duration) string { return t0.Add(d).Format(time.RFC3339) }
	for _, c := range []struct {
		name string
		said savework.Stop
		next time.Duration // of the first try after the save; <0: no hold
	}{
		{"credits, reset known", lines("s-7f3c01a9b2", savework.Credits, at(3*time.Hour)), 3 * time.Hour},
		{"credits, no reset", lines("s-7f3c01a9b2", savework.Credits, ""), FirstTry},
		{"credits, a reset that can't be read", lines("s-7f3c01a9b2", savework.Credits, "tomorrow"), FirstTry},
		{"credits, a reset that passed", lines("s-7f3c01a9b2", savework.Credits, at(-time.Hour)), 0},
		{"credits, a reset years away", lines("s-7f3c01a9b2", savework.Credits, at(9000*time.Hour)), TryDaily},
		{"a time limit", lines("s-7f3c01a9b2", savework.TimeLimit, at(3*time.Hour)), -1},
		{"an error", lines("s-7f3c01a9b2", savework.Error, at(3*time.Hour)), -1},
		{"a reason nobody knows", lines("s-7f3c01a9b2", "holiday", at(3*time.Hour)), -1},
		{"another start", lines("s-00000000ff", savework.Credits, at(3*time.Hour)), -1},
		{"no start", lines("me", savework.Credits, at(3*time.Hour)), -1},
	} {
		h, ok := HoldFromSave(c.said, "acme/app", "s-7f3c01a9b2", "Octo", t0)
		if ok != (c.next >= 0) {
			t.Errorf("%s: a hold %v", c.name, ok)
		}
		if !ok {
			continue
		}
		h, _ = MergeStop(nil, h)
		if h.Account != "octo" || h.Repo != "acme/app" || !h.NextTry().Equal(t0.Add(c.next)) {
			t.Errorf("%s: hold %+v, next try %v; want %v after the save", c.name, h, h.NextTry(), c.next)
		}
	}
	if _, ok := HoldFromSave(lines("s-7f3c01a9b2", savework.Credits, ""), "acme/app", "s-7f3c01a9b2", "", t0); ok {
		t.Error("a hold of nobody's account")
	}
}
